package http_test

import (
	"context"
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
	getOrders func(ctx context.Context, userID uuid.UUID, limit, offset int) ([]repository.Order, int, error)
}

func (m *mockOrderRepository) GetOrders(ctx context.Context, userID uuid.UUID, limit, offset int) ([]repository.Order, int, error) {
	if m.getOrders != nil {
		return m.getOrders(ctx, userID, limit, offset)
	}
	return []repository.Order{}, 0, nil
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
		getOrders: func(_ context.Context, _ uuid.UUID, _, _ int) ([]repository.Order, int, error) {
			return []repository.Order{
				{ID: 1, ActivityID: 42, Status: "created", ReservationID: &resID, CreatedAt: now},
			}, 1, nil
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
	if resp.Total != 1 {
		t.Errorf("expected total=1, got %d", resp.Total)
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
	if resp.Total != 0 || len(resp.Orders) != 0 {
		t.Errorf("expected empty result, got total=%d orders=%d", resp.Total, len(resp.Orders))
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
		getOrders: func(_ context.Context, _ uuid.UUID, _, _ int) ([]repository.Order, int, error) {
			return nil, 0, errors.New("db error")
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

func TestGetOrders_PaginationPassthrough(t *testing.T) {
	var capturedLimit, capturedOffset int
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, _ uuid.UUID, limit, offset int) ([]repository.Order, int, error) {
			capturedLimit = limit
			capturedOffset = offset
			return []repository.Order{}, 0, nil
		},
	}

	handler := apphttp.NewOrderHandler(repo, &mockOrderService{}, testRequestTimeout, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/orders?limit=5&offset=10", nil)
	req = withAuthUser(req)
	rr := httptest.NewRecorder()
	handler.GetOrders(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if capturedLimit != 5 {
		t.Errorf("expected limit=5, got %d", capturedLimit)
	}
	if capturedOffset != 10 {
		t.Errorf("expected offset=10, got %d", capturedOffset)
	}
}

func TestGetOrders_UsesAuthUserID(t *testing.T) {
	authUser := httpmw.AuthenticatedUser{ID: uuid.New(), Email: "test@example.com", Role: "user"}
	var capturedUserID uuid.UUID
	repo := &mockOrderRepository{
		getOrders: func(_ context.Context, userID uuid.UUID, _, _ int) ([]repository.Order, int, error) {
			capturedUserID = userID
			return []repository.Order{}, 0, nil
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
