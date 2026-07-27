package http_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/lib/pq"

	appErr "ticket-system/internal/errors"
	apphttp "ticket-system/internal/http"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/payment"
	"ticket-system/internal/repository"
)

func noopLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// testRequestTimeout is the per-request budget used by handler tests; large
// enough that only the dedicated timeout tests ever hit it.
const testRequestTimeout = 5 * time.Second

// ── Mock service ──────────────────────────────────────────────────────────────

type mockReservationService struct {
	createErr      error
	createID       uuid.UUID
	createFn       func(ctx context.Context) (uuid.UUID, error) // optional ctx-aware override
	confirmErr     error
	confirmFn      func(ctx context.Context) error // optional ctx-aware override
	getReservation *repository.Reservation
	getErr         error
	getFn          func(ctx context.Context) (*repository.Reservation, error) // optional ctx-aware override
	cancelErr      error
	cancelFn       func(ctx context.Context) error // optional ctx-aware override
	checkoutResult repository.CheckoutResult
	checkoutIntent payment.PaymentIntent
	checkoutErr    error
	checkoutFn     func(ctx context.Context) (repository.CheckoutResult, payment.PaymentIntent, error) // optional ctx-aware override
}

func (m *mockReservationService) CreateReservation(ctx context.Context, _ int64, _ int64, _ uuid.UUID, _ int64) (uuid.UUID, error) {
	if m.createFn != nil {
		return m.createFn(ctx)
	}
	return m.createID, m.createErr
}

func (m *mockReservationService) ConfirmReservation(ctx context.Context, _ uuid.UUID, _ uuid.UUID) error {
	if m.confirmFn != nil {
		return m.confirmFn(ctx)
	}
	return m.confirmErr
}

func (m *mockReservationService) GetReservation(ctx context.Context, _ uuid.UUID, _ uuid.UUID) (*repository.Reservation, error) {
	if m.getFn != nil {
		return m.getFn(ctx)
	}
	return m.getReservation, m.getErr
}

func (m *mockReservationService) CancelReservation(ctx context.Context, _ uuid.UUID, _ uuid.UUID) error {
	if m.cancelFn != nil {
		return m.cancelFn(ctx)
	}
	return m.cancelErr
}

func (m *mockReservationService) Checkout(ctx context.Context, _ uuid.UUID, _ uuid.UUID, _ *uuid.UUID) (repository.CheckoutResult, payment.PaymentIntent, error) {
	if m.checkoutFn != nil {
		return m.checkoutFn(ctx)
	}
	return m.checkoutResult, m.checkoutIntent, m.checkoutErr
}

// withAuthUser injects a dummy AuthenticatedUser into the request context.
func withAuthUser(r *http.Request) *http.Request {
	user := httpmw.AuthenticatedUser{ID: uuid.New(), Email: "test@example.com", Role: "user"}
	ctx := context.WithValue(r.Context(), httpmw.UserContextKey, user)
	return r.WithContext(ctx)
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func postCreateReservation(t *testing.T, body string, svc *mockReservationService) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewReservationHandler(svc, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.CreateReservation(rr, req)
	return rr
}

func postConfirmReservation(t *testing.T, id string, svc *mockReservationService) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewReservationHandler(svc, testRequestTimeout, noopLogger())

	r := chi.NewRouter()
	r.Post("/reservations/{id}/confirm", handler.ConfirmReservation)

	req := httptest.NewRequest(http.MethodPost, "/reservations/"+id+"/confirm", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func postCheckout(t *testing.T, id string, svc *mockReservationService) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewReservationHandler(svc, testRequestTimeout, noopLogger())

	r := chi.NewRouter()
	r.Post("/reservations/{id}/checkout", handler.Checkout)

	req := httptest.NewRequest(http.MethodPost, "/reservations/"+id+"/checkout", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func getReservation(t *testing.T, id string, svc *mockReservationService) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewReservationHandler(svc, testRequestTimeout, noopLogger())

	r := chi.NewRouter()
	r.Get("/reservations/{id}", handler.GetReservation)

	req := httptest.NewRequest(http.MethodGet, "/reservations/"+id, nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

// ── CreateReservation ─────────────────────────────────────────────────────────

func TestCreateReservation_Success(t *testing.T) {
	reservationID := uuid.New()
	svc := &mockReservationService{createID: reservationID}

	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)

	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}

	var resp map[string]string
	json.NewDecoder(rr.Body).Decode(&resp)
	if resp["reservation_id"] != reservationID.String() {
		t.Errorf("unexpected reservation_id: %q", resp["reservation_id"])
	}
}

func TestCreateReservation_InvalidJSON(t *testing.T) {
	rr := postCreateReservation(t, `not-json`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateReservation_ZeroActivityID(t *testing.T) {
	rr := postCreateReservation(t, `{"activity_id": 0}`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateReservation_NegativeActivityID(t *testing.T) {
	rr := postCreateReservation(t, `{"activity_id": -1}`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateReservation_ZeroTierID(t *testing.T) {
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 0, "quantity": 1}`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateReservation_NegativeTierID(t *testing.T) {
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": -1, "quantity": 1}`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

// TestCreateReservation_MissingTierID proves tier_id is mandatory, not an
// optional field that defaults to "any tier" — omitting it entirely must be
// rejected the same as an explicit tier_id:0.
func TestCreateReservation_MissingTierID(t *testing.T) {
	rr := postCreateReservation(t, `{"activity_id": 1, "quantity": 1}`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateReservation_ZeroQuantity(t *testing.T) {
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 0}`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateReservation_NegativeQuantity(t *testing.T) {
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": -1}`, &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateReservation_RetryExceed(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrRetryExceed}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", rr.Code)
	}
	if got := rr.Header().Get("Retry-After"); got != "1" {
		t.Errorf("expected Retry-After header %q, got %q", "1", got)
	}
}

func TestCreateReservation_QueueFull(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrQueueFull}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", rr.Code)
	}
	if got := rr.Header().Get("Retry-After"); got != "1" {
		t.Errorf("expected Retry-After header %q, got %q", "1", got)
	}
}

func TestCreateReservation_QueueTimeout(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrQueueTimeout}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

func TestCreateReservation_SoldOut(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrSoldOut}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCreateReservation_AlreadyPurchased(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrAlreadyPurchased}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

// TestCreateReservation_PurchaseLimitExceeded verifies the per-user
// cross-tier ticket limit maps to 409, same as sold-out/already-purchased —
// all three are "you cannot complete this purchase" outcomes, not server errors.
func TestCreateReservation_PurchaseLimitExceeded(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrPurchaseLimitExceeded}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCreateReservation_AlreadyInQueue(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrAlreadyInQueue}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCreateReservation_InternalError(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrActiveReservationsDrift}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestCreateReservation_UserBanned(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrUserBanned}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

// TestCreateReservation_Forbidden pins the previously-missing ErrForbidden
// case: ReservationRepo.CreateReservation returns it when the authenticated
// user's row no longer exists (ban-check hits sql.ErrNoRows), and it must map
// to 403, not fall through to a default 500.
func TestCreateReservation_Forbidden(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrForbidden}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestCreateReservation_QueueClosed(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrQueueClosed}
	rr := postCreateReservation(t, `{"activity_id": 1, "tier_id": 1, "quantity": 1}`, svc)
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", rr.Code)
	}
}

// TestCreateReservation_RequestTimeout verifies the handler-level budget: a
// service call that blocks past REQUEST_TIMEOUT is cut off by the derived
// context and mapped to 408.
func TestCreateReservation_RequestTimeout(t *testing.T) {
	svc := &mockReservationService{createFn: func(ctx context.Context) (uuid.UUID, error) {
		<-ctx.Done() // block until the handler's deadline fires
		return uuid.Nil, ctx.Err()
	}}
	handler := apphttp.NewReservationHandler(svc, 30*time.Millisecond, noopLogger())

	req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(`{"activity_id": 1, "tier_id": 1, "quantity": 1}`))
	req.Header.Set("Content-Type", "application/json")
	req = withAuthUser(req)
	rr := httptest.NewRecorder()

	start := time.Now()
	handler.CreateReservation(rr, req)

	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("handler blocked %v — request timeout not enforced", elapsed)
	}
}

// TestCreateReservation_RequestTimeout_TxAlreadyDone pins the ctx-cancellation
// gap quantified in docs/experiments.md: when REQUEST_TIMEOUT fires mid-
// transaction, database/sql's own context-watcher goroutine can roll the tx
// back out-of-band before the next statement/Commit runs, surfacing
// sql.ErrTxDone rather than a clean context error. The handler must still map
// this to 408, not fall through to a default 500.
func TestCreateReservation_RequestTimeout_TxAlreadyDone(t *testing.T) {
	svc := &mockReservationService{createFn: func(ctx context.Context) (uuid.UUID, error) {
		<-ctx.Done()
		return uuid.Nil, sql.ErrTxDone
	}}
	handler := apphttp.NewReservationHandler(svc, 30*time.Millisecond, noopLogger())

	req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(`{"activity_id": 1, "tier_id": 1, "quantity": 1}`))
	req.Header.Set("Content-Type", "application/json")
	req = withAuthUser(req)
	rr := httptest.NewRecorder()

	handler.CreateReservation(rr, req)

	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

// TestCreateReservation_RequestTimeout_DriverTxCancelled covers the other
// error shape from the same root cause: when the cancellation lands while a
// query is actually in flight, lib/pq surfaces a *pq.Error with SQLSTATE
// 57014 ("canceling statement due to user request") instead.
func TestCreateReservation_RequestTimeout_DriverTxCancelled(t *testing.T) {
	svc := &mockReservationService{createFn: func(ctx context.Context) (uuid.UUID, error) {
		<-ctx.Done()
		return uuid.Nil, &pq.Error{Code: "57014", Message: "canceling statement due to user request"}
	}}
	handler := apphttp.NewReservationHandler(svc, 30*time.Millisecond, noopLogger())

	req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(`{"activity_id": 1, "tier_id": 1, "quantity": 1}`))
	req.Header.Set("Content-Type", "application/json")
	req = withAuthUser(req)
	rr := httptest.NewRecorder()

	handler.CreateReservation(rr, req)

	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

// TestConfirmReservation_RequestTimeout verifies the deadline error mapping on
// the confirm path.
func TestConfirmReservation_RequestTimeout(t *testing.T) {
	svc := &mockReservationService{confirmErr: context.DeadlineExceeded}
	rr := postConfirmReservation(t, uuid.NewString(), svc)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

// TestConfirmReservation_RequestTimeout_DriverShapedError pins the same
// ctx-cancellation gap as TestCreateReservation_RequestTimeout_TxAlreadyDone,
// on the confirm path: a real ctx expiry surfacing as sql.ErrTxDone must still
// map to 408.
func TestConfirmReservation_RequestTimeout_DriverShapedError(t *testing.T) {
	svc := &mockReservationService{confirmFn: func(ctx context.Context) error {
		<-ctx.Done()
		return sql.ErrTxDone
	}}
	handler := apphttp.NewReservationHandler(svc, 30*time.Millisecond, noopLogger())

	r := chi.NewRouter()
	r.Post("/reservations/{id}/confirm", handler.ConfirmReservation)

	id := uuid.New().String()
	req := httptest.NewRequest(http.MethodPost, "/reservations/"+id+"/confirm", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

func TestCreateReservation_RequestBodyTooLarge(t *testing.T) {
	handler := apphttp.NewReservationHandler(&mockReservationService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/reservations", strings.NewReader(`{"activity_id":1,"tier_id":1,"quantity":1}`))
	req.Header.Set("Content-Type", "application/json")
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	req.Body = http.MaxBytesReader(rr, req.Body, 1)
	handler.CreateReservation(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d", rr.Code)
	}
}

// ── ConfirmReservation ────────────────────────────────────────────────────────

func TestConfirmReservation_Success(t *testing.T) {
	rr := postConfirmReservation(t, uuid.New().String(), &mockReservationService{})
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestConfirmReservation_InvalidUUID(t *testing.T) {
	rr := postConfirmReservation(t, "not-a-uuid", &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestConfirmReservation_Expired(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrReservationExpired}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusGone {
		t.Errorf("expected 410, got %d", rr.Code)
	}
}

func TestConfirmReservation_AlreadyConfirmed(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrReservationAlreadyConfirmed}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestConfirmReservation_Cancelled(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrReservationCancelled}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusGone {
		t.Errorf("expected 410, got %d", rr.Code)
	}
}

func TestConfirmReservation_NotFound(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrReservationNotFound}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestConfirmReservation_Forbidden(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrForbidden}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

// TestConfirmReservation_Forbidden_Wrapped pins the switch-equality fragility
// fixed by this change: under the old `switch err {}` (direct equality), a
// wrapped sentinel would fail every case and silently fall to 500. errors.Is
// must see through the wrap.
func TestConfirmReservation_Forbidden_Wrapped(t *testing.T) {
	svc := &mockReservationService{confirmErr: fmt.Errorf("repo: %w", appErr.ErrForbidden)}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestConfirmReservation_UserBanned(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrUserBanned}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestConfirmReservation_InternalError(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrActiveReservationsDrift}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── GetReservation ────────────────────────────────────────────────────────────

func TestGetReservation_Success(t *testing.T) {
	resID := uuid.New()
	res := &repository.Reservation{
		ID:         resID,
		ActivityID: 1,
		TierID:     2,
		UserID:     uuid.New(),
		Status:     "active",
		ExpiresAt:  time.Now().Add(5 * time.Minute),
		CreatedAt:  time.Now(),
	}
	svc := &mockReservationService{getReservation: res}
	rr := getReservation(t, resID.String(), svc)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
	var resp map[string]any
	json.NewDecoder(rr.Body).Decode(&resp)
	if resp["id"] != resID.String() {
		t.Errorf("unexpected id: %v", resp["id"])
	}
	if resp["status"] != "active" {
		t.Errorf("unexpected status: %v", resp["status"])
	}
	if resp["tier_id"] != float64(2) {
		t.Errorf("unexpected tier_id: %v", resp["tier_id"])
	}
}

func TestGetReservation_InvalidUUID(t *testing.T) {
	rr := getReservation(t, "not-a-uuid", &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestGetReservation_NotFound(t *testing.T) {
	svc := &mockReservationService{getErr: appErr.ErrReservationNotFound}
	rr := getReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestGetReservation_Forbidden(t *testing.T) {
	svc := &mockReservationService{getErr: appErr.ErrForbidden}
	rr := getReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestGetReservation_InternalError(t *testing.T) {
	svc := &mockReservationService{getErr: appErr.ErrActiveReservationsDrift}
	rr := getReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── CancelReservation ─────────────────────────────────────────────────────────

func deleteReservation(t *testing.T, id string, svc *mockReservationService) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewReservationHandler(svc, testRequestTimeout, noopLogger())

	r := chi.NewRouter()
	r.Delete("/reservations/{id}", handler.CancelReservation)

	req := httptest.NewRequest(http.MethodDelete, "/reservations/"+id, nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func TestCancelReservation_Success(t *testing.T) {
	rr := deleteReservation(t, uuid.New().String(), &mockReservationService{})
	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
	if rr.Body.Len() != 0 {
		t.Errorf("expected empty body, got %q", rr.Body.String())
	}
}

func TestCancelReservation_InvalidUUID(t *testing.T) {
	rr := deleteReservation(t, "not-a-uuid", &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCancelReservation_NotFound(t *testing.T) {
	svc := &mockReservationService{cancelErr: appErr.ErrReservationNotFound}
	rr := deleteReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestCancelReservation_Forbidden(t *testing.T) {
	svc := &mockReservationService{cancelErr: appErr.ErrForbidden}
	rr := deleteReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestCancelReservation_AlreadyConfirmed(t *testing.T) {
	svc := &mockReservationService{cancelErr: appErr.ErrReservationAlreadyConfirmed}
	rr := deleteReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCancelReservation_Expired(t *testing.T) {
	svc := &mockReservationService{cancelErr: appErr.ErrReservationExpired}
	rr := deleteReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusGone {
		t.Errorf("expected 410, got %d", rr.Code)
	}
}

func TestCancelReservation_AlreadyCancelled(t *testing.T) {
	svc := &mockReservationService{cancelErr: appErr.ErrReservationCancelled}
	rr := deleteReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusGone {
		t.Errorf("expected 410, got %d", rr.Code)
	}
}

func TestCancelReservation_InternalError(t *testing.T) {
	svc := &mockReservationService{cancelErr: appErr.ErrActiveReservationsDrift}
	rr := deleteReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// serveWithin runs the router and fails the test if the handler has not
// returned within budget.
//
// The obvious shape — call ServeHTTP directly, then assert on elapsed time —
// cannot report anything when the deadline is missing: the stub below waits on
// ctx.Done(), so a handler that never sets a deadline never returns and the
// assertion after it never runs. The test hangs until the package-wide timeout
// panics, which is a failure, but one that says nothing about why. Handing the
// call to a goroutine keeps the diagnosis in the test that owns it.
//
// The recorder is only read after done closes, so the timeout path never races
// the still-running handler.
func serveWithin(t *testing.T, budget time.Duration, r http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.ServeHTTP(rr, req)
	}()
	select {
	case <-done:
		return rr
	case <-time.After(budget):
		t.Fatalf("handler still running after %v — request timeout not enforced", budget)
		return nil
	}
}

// TestCancelReservation_RequestTimeout matters more than the read paths:
// cancel writes ticket_stock. Without a request budget the only bound is the
// server's WriteTimeout, long enough for a stalled transaction to keep holding
// a pool connection and the stock row's lock after the caller has given up.
func TestCancelReservation_RequestTimeout(t *testing.T) {
	svc := &mockReservationService{cancelFn: func(ctx context.Context) error {
		<-ctx.Done() // returns only once the handler's deadline fires
		return ctx.Err()
	}}
	handler := apphttp.NewReservationHandler(svc, 30*time.Millisecond, noopLogger())

	r := chi.NewRouter()
	r.Delete("/reservations/{id}", handler.CancelReservation)
	req := withAuthUser(httptest.NewRequest(http.MethodDelete, "/reservations/"+uuid.New().String(), nil))

	rr := serveWithin(t, 2*time.Second, r, req)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

func TestGetReservation_RequestTimeout(t *testing.T) {
	svc := &mockReservationService{getFn: func(ctx context.Context) (*repository.Reservation, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	handler := apphttp.NewReservationHandler(svc, 30*time.Millisecond, noopLogger())

	r := chi.NewRouter()
	r.Get("/reservations/{id}", handler.GetReservation)
	req := withAuthUser(httptest.NewRequest(http.MethodGet, "/reservations/"+uuid.New().String(), nil))

	rr := serveWithin(t, 2*time.Second, r, req)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

// ── Checkout ──────────────────────────────────────────────────────────────────

func TestCheckout_Success(t *testing.T) {
	svc := &mockReservationService{
		checkoutResult: repository.CheckoutResult{OrderID: 42, AmountCents: 150000, Currency: "TWD", Status: "pending_payment"},
		checkoutIntent: payment.PaymentIntent{ID: "pi_mock_abc", Status: "pending", AmountCents: 150000, Currency: "TWD"},
	}
	resID := uuid.New()
	rr := postCheckout(t, resID.String(), svc)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", rr.Code)
	}

	var resp apphttp.CheckoutResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.OrderID != 42 {
		t.Errorf("expected order_id 42, got %d", resp.OrderID)
	}
	if resp.ReservationID != resID.String() {
		t.Errorf("expected reservation_id %s, got %s", resID, resp.ReservationID)
	}
	if resp.Status != "pending_payment" {
		t.Errorf("expected status pending_payment, got %q", resp.Status)
	}
	if resp.AmountCents != 150000 || resp.Currency != "TWD" {
		t.Errorf("expected 150000/TWD, got %d/%q", resp.AmountCents, resp.Currency)
	}
	if resp.PaymentIntentID != "pi_mock_abc" || resp.PaymentStatus != "pending" {
		t.Errorf("expected intent pi_mock_abc/pending, got %q/%q", resp.PaymentIntentID, resp.PaymentStatus)
	}
}

func TestCheckout_InvalidReservationID(t *testing.T) {
	rr := postCheckout(t, "not-a-uuid", &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCheckout_NotFound(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrReservationNotFound}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestCheckout_Forbidden(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrForbidden}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestCheckout_UserBanned(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrUserBanned}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestCheckout_AlreadyConfirmed(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrReservationAlreadyConfirmed}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCheckout_Expired(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrReservationExpired}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusGone {
		t.Errorf("expected 410, got %d", rr.Code)
	}
}

func TestCheckout_Cancelled(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrReservationCancelled}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusGone {
		t.Errorf("expected 410, got %d", rr.Code)
	}
}

func TestCheckout_ProviderUnavailable(t *testing.T) {
	svc := &mockReservationService{checkoutErr: fmt.Errorf("%w: gateway down", appErr.ErrPaymentProviderUnavailable)}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusBadGateway {
		t.Errorf("expected 502, got %d", rr.Code)
	}
}

func TestCheckout_InternalError(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrActiveReservationsDrift}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestCheckout_RequestTimeout(t *testing.T) {
	svc := &mockReservationService{checkoutErr: context.DeadlineExceeded}
	rr := postCheckout(t, uuid.New().String(), svc)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

// TestCheckout_RequestTimeout_DriverShapedError pins the same ctx-cancellation
// gap on the checkout path: a real ctx expiry surfacing as a *pq.Error
// SQLSTATE 57014 (query cancelled mid-flight) must still map to 408.
func TestCheckout_RequestTimeout_DriverShapedError(t *testing.T) {
	svc := &mockReservationService{checkoutFn: func(ctx context.Context) (repository.CheckoutResult, payment.PaymentIntent, error) {
		<-ctx.Done()
		return repository.CheckoutResult{}, payment.PaymentIntent{}, &pq.Error{Code: "57014", Message: "canceling statement due to user request"}
	}}
	handler := apphttp.NewReservationHandler(svc, 30*time.Millisecond, noopLogger())

	r := chi.NewRouter()
	r.Post("/reservations/{id}/checkout", handler.Checkout)

	req := httptest.NewRequest(http.MethodPost, "/reservations/"+uuid.New().String()+"/checkout", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

// postCheckoutWithIdempotencyKey is a small variant of postCheckout that sets
// the Idempotency-Key header — kept separate so postCheckout's 11 existing
// callers stay untouched.
func postCheckoutWithIdempotencyKey(t *testing.T, id, idempotencyKey string, svc *mockReservationService) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewReservationHandler(svc, testRequestTimeout, noopLogger())

	r := chi.NewRouter()
	r.Post("/reservations/{id}/checkout", handler.Checkout)

	req := httptest.NewRequest(http.MethodPost, "/reservations/"+id+"/checkout", nil)
	req.Header.Set("Idempotency-Key", idempotencyKey)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func TestCheckout_IdempotencyKeyHeader_InvalidUUID(t *testing.T) {
	rr := postCheckoutWithIdempotencyKey(t, uuid.New().String(), "not-a-uuid", &mockReservationService{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCheckout_IdempotencyKeyConflict(t *testing.T) {
	svc := &mockReservationService{checkoutErr: appErr.ErrIdempotencyKeyConflict}
	rr := postCheckoutWithIdempotencyKey(t, uuid.New().String(), uuid.New().String(), svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}
