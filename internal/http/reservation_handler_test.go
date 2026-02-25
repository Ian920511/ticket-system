package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	apphttp "ticket-system/internal/http"
	httpmw "ticket-system/internal/http/middleware"
)

func noopLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// ── Mock service ──────────────────────────────────────────────────────────────

type mockReservationService struct {
	createErr  error
	createID   uuid.UUID
	confirmErr error
}

func (m *mockReservationService) CreateReservation(_ context.Context, _ int64, _ uuid.UUID) (uuid.UUID, error) {
	return m.createID, m.createErr
}

func (m *mockReservationService) ConfirmReservation(_ context.Context, _ uuid.UUID, _ uuid.UUID) error {
	return m.confirmErr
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
	handler := apphttp.NewReservationHandler(svc, noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.CreateReservation(rr, req)
	return rr
}

func postConfirmReservation(t *testing.T, id string, svc *mockReservationService) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewReservationHandler(svc, noopLogger())

	r := chi.NewRouter()
	r.Post("/reservations/{id}/confirm", handler.ConfirmReservation)

	req := httptest.NewRequest(http.MethodPost, "/reservations/"+id+"/confirm", nil)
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
}

func TestCreateReservation_QueueFull(t *testing.T) {
	svc := &mockReservationService{createErr: appErr.ErrQueueFull}
	rr := postCreateReservation(t, `{"activity_id": 1}`, svc)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", rr.Code)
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

func TestCreateReservation_RequestBodyTooLarge(t *testing.T) {
	handler := apphttp.NewReservationHandler(&mockReservationService{}, noopLogger())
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

func TestConfirmReservation_SoldOut(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrSoldOut}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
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

func TestConfirmReservation_InternalError(t *testing.T) {
	svc := &mockReservationService{confirmErr: appErr.ErrActiveReservationsDrift}
	rr := postConfirmReservation(t, uuid.New().String(), svc)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}
