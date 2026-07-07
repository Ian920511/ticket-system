package http_test

import (
	"bytes"
	"context"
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
	getReservation *repository.Reservation
	getErr         error
	cancelErr      error
	checkoutResult repository.CheckoutResult
	checkoutIntent payment.PaymentIntent
	checkoutErr    error
}

func (m *mockReservationService) CreateReservation(ctx context.Context, _ int64, _ uuid.UUID) (uuid.UUID, error) {
	if m.createFn != nil {
		return m.createFn(ctx)
	}
	return m.createID, m.createErr
}

func (m *mockReservationService) ConfirmReservation(_ context.Context, _ uuid.UUID, _ uuid.UUID) error {
	return m.confirmErr
}

func (m *mockReservationService) GetReservation(_ context.Context, _ uuid.UUID, _ uuid.UUID) (*repository.Reservation, error) {
	return m.getReservation, m.getErr
}

func (m *mockReservationService) CancelReservation(_ context.Context, _ uuid.UUID, _ uuid.UUID) error {
	return m.cancelErr
}

func (m *mockReservationService) Checkout(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ *uuid.UUID) (repository.CheckoutResult, payment.PaymentIntent, error) {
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

	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)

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

func TestCreateReservation_RetryExceed(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrRetryExceed}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", rr.Code)
	}
	if got := rr.Header().Get("Retry-After"); got != "1" {
		t.Errorf("expected Retry-After header %q, got %q", "1", got)
	}
}

func TestCreateReservation_QueueFull(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrQueueFull}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", rr.Code)
	}
	if got := rr.Header().Get("Retry-After"); got != "1" {
		t.Errorf("expected Retry-After header %q, got %q", "1", got)
	}
}

func TestCreateReservation_QueueTimeout(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrQueueTimeout}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

func TestCreateReservation_SoldOut(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrSoldOut}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCreateReservation_AlreadyPurchased(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrAlreadyPurchased}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCreateReservation_AlreadyInQueue(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrAlreadyInQueue}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestCreateReservation_InternalError(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrActiveReservationsDrift}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestCreateReservation_UserBanned(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrUserBanned}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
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

	req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(`{"activity_id": 1}`))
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

// TestConfirmReservation_RequestTimeout verifies the deadline error mapping on
// the confirm path.
func TestConfirmReservation_RequestTimeout(t *testing.T) {
	svc := &mockReservationService{confirmErr: context.DeadlineExceeded}
	rr := postConfirmReservation(t, uuid.NewString(), svc)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

func TestCreateReservation_RequestBodyTooLarge(t *testing.T) {
	handler := apphttp.NewReservationHandler(&mockReservationService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/reservations", strings.NewReader(`{"activity_id":1}`))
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
