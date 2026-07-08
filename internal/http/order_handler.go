package http

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/repository"
	"ticket-system/internal/validator"
)

type orderRepository interface {
	GetOrders(ctx context.Context, userID uuid.UUID, limit, offset int) ([]repository.Order, int, error)
}

type orderService interface {
	Refund(ctx context.Context, orderID int64, userID uuid.UUID) error
}

type OrderHandler struct {
	repo           orderRepository
	svc            orderService
	requestTimeout time.Duration
	logger         *slog.Logger
}

func NewOrderHandler(repo orderRepository, svc orderService, requestTimeout time.Duration, logger *slog.Logger) *OrderHandler {
	return &OrderHandler{
		repo:           repo,
		svc:            svc,
		requestTimeout: requestTimeout,
		logger:         logger.With("handler", "order"),
	}
}

func (h *OrderHandler) requestCtx(r *http.Request) (context.Context, context.CancelFunc) {
	if h.requestTimeout <= 0 {
		return r.Context(), func() {}
	}
	return context.WithTimeout(r.Context(), h.requestTimeout)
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

// Refund initiates a refund for orderID: validates ownership/refundability,
// then asks the payment provider to reverse the charge. The order/reservation/
// stock transition itself happens later, when the provider's refund webhook
// is delivered — this endpoint only kicks that process off.
//
//	@Summary		Refund order
//	@Description	Initiates a refund for a paid order. The order/reservation/stock transition happens asynchronously when the provider's refund webhook is delivered.
//	@Tags			orders
//	@Security		BearerAuth
//	@Param			id	path	int	true	"Order ID"	example(1)
//	@Success		202	"Accepted — refund initiated with the payment provider"
//	@Failure		400	{object}	ErrorResponse	"Invalid order id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Order belongs to a different user"
//	@Failure		404	{object}	ErrorResponse	"Order not found"
//	@Failure		408	{object}	ErrorResponse	"Request timed out"
//	@Failure		409	{object}	ErrorResponse	"Order not refundable"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Failure		502	{object}	ErrorResponse	"Payment provider unavailable"
//	@Router			/orders/{id}/refund [post]
func (h *OrderHandler) Refund(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	orderID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || validator.PositiveInt64(orderID) != nil {
		writeError(w, "invalid order id", http.StatusBadRequest)
		return
	}

	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx, cancel := h.requestCtx(r)
	defer cancel()
	err = h.svc.Refund(ctx, orderID, user.ID)
	reqID := chimiddleware.GetReqID(r.Context())

	switch {
	case err == nil:
		w.WriteHeader(http.StatusAccepted)

	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		h.logger.WarnContext(r.Context(), "request timed out", "order_id", orderID, "request_id", reqID)
		writeError(w, "request timed out", http.StatusRequestTimeout)

	case errors.Is(err, appErr.ErrOrderNotFound):
		h.logger.WarnContext(r.Context(), "order not found", "order_id", orderID, "request_id", reqID)
		writeError(w, "order not found", http.StatusNotFound)

	case errors.Is(err, appErr.ErrForbidden):
		h.logger.WarnContext(r.Context(), "order owned by different user", "order_id", orderID, "request_id", reqID)
		writeError(w, "forbidden", http.StatusForbidden)

	case errors.Is(err, appErr.ErrOrderNotRefundable):
		h.logger.WarnContext(r.Context(), "order not refundable", "order_id", orderID, "request_id", reqID)
		writeError(w, "order not refundable", http.StatusConflict)

	case errors.Is(err, appErr.ErrPaymentProviderUnavailable):
		h.logger.ErrorContext(r.Context(), "payment provider unavailable", "order_id", orderID, "request_id", reqID, "error", err)
		writeError(w, "payment provider unavailable, please retry", http.StatusBadGateway)

	default:
		h.logger.ErrorContext(r.Context(), "refund failed", "order_id", orderID, "request_id", reqID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
	}
}
