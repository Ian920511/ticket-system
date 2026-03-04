package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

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

	handler := apphttp.NewOrderHandler(repo, noopLogger())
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

	handler := apphttp.NewOrderHandler(repo, noopLogger())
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
	handler := apphttp.NewOrderHandler(&mockOrderRepository{}, noopLogger())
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

	handler := apphttp.NewOrderHandler(repo, noopLogger())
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

	handler := apphttp.NewOrderHandler(repo, noopLogger())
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

	handler := apphttp.NewOrderHandler(repo, noopLogger())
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
