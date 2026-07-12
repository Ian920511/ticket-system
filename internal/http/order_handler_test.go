package http_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	apphttp "ticket-system/internal/http"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/repository"
)

// ── Mock orderRepository ──────────────────────────────────────────────────────

type mockOrderRepository struct {
	getOrders func(ctx context.Context, userID uuid.UUID, limit int, afterCreatedAt *time.Time, afterID *int64) ([]repository.Order, bool, error)
}

func (m *mockOrderRepository) GetOrders(ctx context.Context, userID uuid.UUID, limit int, afterCreatedAt *time.Time, afterID *int64) ([]repository.Order, bool, error) {
	if m.getOrders != nil {
		return m.getOrders(ctx, userID, limit, afterCreatedAt, afterID)
	}
	return []repository.Order{}, false, nil
}

// ── Mock orderService ────────────────────────────────────────────────────────

type mockOrderService struct {
	refund func(ctx context.Context, orderID int64, userID uuid.UUID) error
}

func (m *mockOrderService) Refund(ctx context.Context, orderID int64, userID uuid.UUID) error {
	if m.refund != nil {
		return m.refund(ctx, orderID, userID)
	}
	return nil
}

// postRefund drives POST /orders/{id}/refund through a real chi router (like
// postCheckout in reservation_handler_test.go) so chi.URLParam and the auth
// middleware's context value are both wired up.
func postRefund(t *testing.T, id string, svc *mockOrderService, authed bool) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewOrderHandler(&mockOrderRepository{}, svc, testRequestTimeout, noopLogger())

	r := chi.NewRouter()
	r.Post("/orders/{id}/refund", handler.Refund)

	req := httptest.NewRequest(http.MethodPost, "/orders/"+id+"/refund", nil)
	if authed {
		req = withAuthUser(req)
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

// ── Tests ─────────────────────────────────────────────────────────────────────

func TestGetOrders_Success(t *testing.T) {
	resID := uuid.New()
	now := time.Now().UTC().Truncate(time.Second)
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, _ uuid.UUID, _ int, _ *time.Time, _ *int64) ([]repository.Order, bool, error) {
			return []repository.Order{
				{ID: 1, ActivityID: 42, Status: "created", ReservationID: &resID, CreatedAt: now},
			}, false, nil
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var resp apphttp.ListOrdersResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.NextCursor != nil {
		t.Errorf("expected nil next_cursor, got %+v", resp.NextCursor)
	}
	if len(resp.Orders) != 1 {
		t.Fatalf("expected 1 order, got %d", len(resp.Orders))
	}
	if resp.Orders[0].ID != 1 || resp.Orders[0].ActivityID != 42 || resp.Orders[0].Status != "created" {
		t.Errorf("unexpected order fields: %+v", resp.Orders[0])
	}
}

func TestGetOrders_Empty(t *testing.T) {
	repo := &mockOrderRepository{}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var resp apphttp.ListOrdersResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Orders) != 0 {
		t.Errorf("expected empty result, got orders=%d", len(resp.Orders))
	}
	if resp.NextCursor != nil {
		t.Errorf("expected nil next_cursor, got %+v", resp.NextCursor)
	}
}

func TestGetOrders_Unauthorized(t *testing.T) {
	handler := apphttp.NewOrderHandler(&mockOrderRepository{}, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	// no auth user injected into context
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
}

func TestGetOrders_RepoError(t *testing.T) {
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, _ uuid.UUID, _ int, _ *time.Time, _ *int64) ([]repository.Order, bool, error) {
			return nil, false, errors.New("db error")
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rr.Code)
	}
}

func TestGetOrders_CursorPassthrough(t *testing.T) {
	var capturedLimit int
	var capturedCreatedAt *time.Time
	var capturedID *int64
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, _ uuid.UUID, limit int, afterCreatedAt *time.Time, afterID *int64) ([]repository.Order, bool, error) {
			capturedLimit = limit
			capturedCreatedAt = afterCreatedAt
			capturedID = afterID
			return []repository.Order{}, false, nil
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders?limit=5&after_created_at=2026-07-01T00:00:00Z&after_id=10", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if capturedLimit != 5 {
		t.Errorf("expected limit=5, got %d", capturedLimit)
	}
	wantTime, _ := time.Parse(time.RFC3339, "2026-07-01T00:00:00Z")
	if capturedCreatedAt == nil || !capturedCreatedAt.Equal(wantTime) {
		t.Errorf("expected afterCreatedAt=%v, got %v", wantTime, capturedCreatedAt)
	}
	if capturedID == nil || *capturedID != 10 {
		t.Errorf("expected afterID=10, got %v", capturedID)
	}
}

func TestGetOrders_PartialCursorFallsBackToFirstPage(t *testing.T) {
	var capturedCreatedAt *time.Time
	var capturedID *int64
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, _ uuid.UUID, _ int, afterCreatedAt *time.Time, afterID *int64) ([]repository.Order, bool, error) {
			capturedCreatedAt = afterCreatedAt
			capturedID = afterID
			return []repository.Order{}, false, nil
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders?after_id=10", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if capturedCreatedAt != nil || capturedID != nil {
		t.Errorf("expected both cursor params nil for a partial pair, got createdAt=%v id=%v", capturedCreatedAt, capturedID)
	}
}

func TestGetOrders_MalformedAfterCreatedAtFallsBackToFirstPage(t *testing.T) {
	var capturedCreatedAt *time.Time
	var capturedID *int64
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, _ uuid.UUID, _ int, afterCreatedAt *time.Time, afterID *int64) ([]repository.Order, bool, error) {
			capturedCreatedAt = afterCreatedAt
			capturedID = afterID
			return []repository.Order{}, false, nil
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders?after_created_at=not-a-date&after_id=10", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if capturedCreatedAt != nil || capturedID != nil {
		t.Errorf("expected both cursor params nil for a malformed timestamp, got createdAt=%v id=%v", capturedCreatedAt, capturedID)
	}
}

func TestGetOrders_NextCursorInResponse(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, _ uuid.UUID, _ int, _ *time.Time, _ *int64) ([]repository.Order, bool, error) {
			return []repository.Order{
				{ID: 2, ActivityID: 1, Status: "created", CreatedAt: now},
				{ID: 1, ActivityID: 1, Status: "created", CreatedAt: now.Add(-time.Minute)},
			}, true, nil
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var resp apphttp.ListOrdersResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.NextCursor == nil {
		t.Fatal("expected non-nil next_cursor")
	}
	if resp.NextCursor.AfterID != 1 {
		t.Errorf("expected next_cursor.after_id=1 (last row), got %d", resp.NextCursor.AfterID)
	}
	if !resp.NextCursor.AfterCreatedAt.Equal(now.Add(-time.Minute)) {
		t.Errorf("expected next_cursor.after_created_at=%v, got %v", now.Add(-time.Minute), resp.NextCursor.AfterCreatedAt)
	}
}

func TestGetOrders_UsesAuthUserID(t *testing.T) {
	authUser := httpmw.AuthenticatedUser{ID: uuid.New(), Email: "test@example.com", Role: "user"}
	var capturedUserID uuid.UUID
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, userID uuid.UUID, _ int, _ *time.Time, _ *int64) ([]repository.Order, bool, error) {
			capturedUserID = userID
			return []repository.Order{}, false, nil
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	ctx := context.WithValue(req.Context(), httpmw.UserContextKey, authUser)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if capturedUserID != authUser.ID {
		t.Errorf("expected userID=%v, got %v", authUser.ID, capturedUserID)
	}
}

// ── Refund ────────────────────────────────────────────────────────────────────

func TestRefund_Success(t *testing.T) {
	rr := postRefund(t, "42", &mockOrderService{}, true)
	if rr.Code != http.StatusAccepted {
		t.Errorf("expected 202, got %d", rr.Code)
	}
}

func TestRefund_InvalidOrderID(t *testing.T) {
	called := false
	svc := &mockOrderService{refund: func(context.Context, int64, uuid.UUID) error {
		called = true
		return nil
	}}
	rr := postRefund(t, "not-a-number", svc, true)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
	if called {
		t.Error("expected service to never be called for an invalid order id")
	}
}

func TestRefund_Unauthorized(t *testing.T) {
	rr := postRefund(t, "42", &mockOrderService{}, false)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestRefund_OrderNotFound(t *testing.T) {
	svc := &mockOrderService{refund: func(context.Context, int64, uuid.UUID) error {
		return appErr.ErrOrderNotFound
	}}
	rr := postRefund(t, "42", svc, true)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestRefund_Forbidden(t *testing.T) {
	svc := &mockOrderService{refund: func(context.Context, int64, uuid.UUID) error {
		return appErr.ErrForbidden
	}}
	rr := postRefund(t, "42", svc, true)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestRefund_NotRefundable(t *testing.T) {
	svc := &mockOrderService{refund: func(context.Context, int64, uuid.UUID) error {
		return appErr.ErrOrderNotRefundable
	}}
	rr := postRefund(t, "42", svc, true)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestRefund_ProviderUnavailable(t *testing.T) {
	svc := &mockOrderService{refund: func(context.Context, int64, uuid.UUID) error {
		return appErr.ErrPaymentProviderUnavailable
	}}
	rr := postRefund(t, "42", svc, true)
	if rr.Code != http.StatusBadGateway {
		t.Errorf("expected 502, got %d", rr.Code)
	}
}

func TestRefund_RequestTimeout(t *testing.T) {
	svc := &mockOrderService{refund: func(context.Context, int64, uuid.UUID) error {
		return context.DeadlineExceeded
	}}
	rr := postRefund(t, "42", svc, true)
	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

// TestRefund_RequestTimeout_DriverShapedError pins the same ctx-cancellation
// gap covered for the reservation handlers, on the refund path: a real ctx
// expiry surfacing as sql.ErrTxDone must still map to 408, not fall through
// to a default 500.
func TestRefund_RequestTimeout_DriverShapedError(t *testing.T) {
	svc := &mockOrderService{refund: func(ctx context.Context, _ int64, _ uuid.UUID) error {
		<-ctx.Done()
		return sql.ErrTxDone
	}}
	handler := apphttp.NewOrderHandler(&mockOrderRepository{}, svc, 30*time.Millisecond, noopLogger())

	r := chi.NewRouter()
	r.Post("/orders/{id}/refund", handler.Refund)

	req := httptest.NewRequest(http.MethodPost, "/orders/42/refund", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusRequestTimeout {
		t.Errorf("expected 408, got %d", rr.Code)
	}
}

func TestRefund_UsesAuthUserID(t *testing.T) {
	authUser := httpmw.AuthenticatedUser{ID: uuid.New(), Email: "test@example.com", Role: "user"}
	var capturedOrderID int64
	var capturedUserID uuid.UUID
	svc := &mockOrderService{refund: func(_ context.Context, orderID int64, userID uuid.UUID) error {
		capturedOrderID = orderID
		capturedUserID = userID
		return nil
	}}

	handler := apphttp.NewOrderHandler(&mockOrderRepository{}, svc, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Post("/orders/{id}/refund", handler.Refund)

	req := httptest.NewRequest(http.MethodPost, "/orders/42/refund", nil)
	ctx := context.WithValue(req.Context(), httpmw.UserContextKey, authUser)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rr.Code)
	}
	if capturedOrderID != 42 {
		t.Errorf("expected orderID=42, got %d", capturedOrderID)
	}
	if capturedUserID != authUser.ID {
		t.Errorf("expected userID=%v, got %v", authUser.ID, capturedUserID)
	}
}
