package http

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/repository"
	"ticket-system/internal/validator"
)

type orderRepository interface {
	GetOrders(ctx context.Context, userID uuid.UUID, limit, offset int) ([]repository.Order, int, error)
}

type OrderHandler struct {
	repo   orderRepository
	logger *slog.Logger
}

func NewOrderHandler(repo orderRepository, logger *slog.Logger) *OrderHandler {
	return &OrderHandler{
		repo:   repo,
		logger: logger.With("handler", "order"),
	}
}

// ListOrdersResponse is the response body for GET /orders.
type ListOrdersResponse struct {
	Total  int              `json:"total"`
	Orders []repository.Order `json:"orders"`
}

// GetOrders returns the authenticated user's orders with pagination.
//
//	@Summary		List orders
//	@Description	Returns all orders for the authenticated user with pagination support
//	@Tags			orders
//	@Produce		json
//	@Security		BearerAuth
//	@Param			limit	query		int	false	"Page size (1-100, default 20)"
//	@Param			offset	query		int	false	"Offset (default 0)"
//	@Success		200		{object}	ListOrdersResponse
//	@Failure		401		{object}	ErrorResponse	"Unauthorized"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/orders [get]
func (h *OrderHandler) GetOrders(w http.ResponseWriter, r *http.Request) {
	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	limit, offset := validator.Pagination(
		r.URL.Query().Get("limit"),
		r.URL.Query().Get("offset"),
	)

	orders, total, err := h.repo.GetOrders(r.Context(), user.ID, limit, offset)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "get orders failed", "user_id", user.ID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, ListOrdersResponse{Total: total, Orders: orders})
}
