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
	GetOrders(ctx context.Context, userID uuid.UUID, limit int, afterCreatedAt *time.Time, afterID *int64) ([]repository.Order, bool, error)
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

// OrdersNextCursor carries the after_created_at/after_id pair for the next page.
type OrdersNextCursor struct {
	AfterCreatedAt time.Time `json:"after_created_at"`
	AfterID        int64     `json:"after_id"`
}

// ListOrdersResponse is the response body for GET /orders.
type ListOrdersResponse struct {
	Orders     []repository.Order `json:"orders"`
	NextCursor *OrdersNextCursor  `json:"next_cursor"`
}

// GetOrders returns the authenticated user's orders, using keyset (cursor) pagination.
//
//	@Summary		List orders
//	@Description	Returns the authenticated user's orders ordered newest first, using keyset (cursor) pagination
//	@Tags			orders
//	@Produce		json
//	@Security		BearerAuth
//	@Param			limit				query		int		false	"Page size (1-100, default 20)"
//	@Param			after_created_at	query		string	false	"Return orders before this created_at (RFC3339, from a previous response's next_cursor); must be paired with after_id"
//	@Param			after_id			query		int		false	"Tie-break for after_created_at (from a previous response's next_cursor); must be paired with after_created_at"
//	@Success		200					{object}	ListOrdersResponse
//	@Failure		401					{object}	ErrorResponse	"Unauthorized"
//	@Failure		500					{object}	ErrorResponse	"Internal error"
//	@Router			/orders [get]
func (h *OrderHandler) GetOrders(w http.ResponseWriter, r *http.Request) {
	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	limit := validator.Limit(r.URL.Query().Get("limit"))
	afterCreatedAt := validator.OptionalRFC3339(r.URL.Query().Get("after_created_at"))
	afterID := validator.OptionalInt64(r.URL.Query().Get("after_id"))
	if afterCreatedAt == nil || afterID == nil {
		afterCreatedAt, afterID = nil, nil
	}

	orders, hasMore, err := h.repo.GetOrders(r.Context(), user.ID, limit, afterCreatedAt, afterID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "get orders failed", "user_id", user.ID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	var nextCursor *OrdersNextCursor
	if hasMore && len(orders) > 0 {
		last := orders[len(orders)-1]
		nextCursor = &OrdersNextCursor{AfterCreatedAt: last.CreatedAt, AfterID: last.ID}
	}
	writeJSON(w, http.StatusOK, ListOrdersResponse{Orders: orders, NextCursor: nextCursor})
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
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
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
		writeRequestTimedOut(w)

	case errors.Is(err, appErr.ErrOrderNotFound):
		h.logger.WarnContext(r.Context(), "order not found", "order_id", orderID, "request_id", reqID)
		writeError(w, "order not found", http.StatusNotFound)

	case errors.Is(err, appErr.ErrForbidden):
		h.logger.WarnContext(r.Context(), "order owned by different user", "order_id", orderID, "request_id", reqID)
		writeForbidden(w)

	case errors.Is(err, appErr.ErrOrderNotRefundable):
		h.logger.WarnContext(r.Context(), "order not refundable", "order_id", orderID, "request_id", reqID)
		writeError(w, "order not refundable", http.StatusConflict)

	case errors.Is(err, appErr.ErrPaymentProviderUnavailable):
		h.logger.ErrorContext(r.Context(), "payment provider unavailable", "order_id", orderID, "request_id", reqID, "error", err)
		writePaymentProviderUnavailable(w)

	case requestTimedOut(ctx):
		h.logger.WarnContext(r.Context(), "request timed out", "order_id", orderID, "request_id", reqID)
		writeRequestTimedOut(w)

	default:
		h.logger.ErrorContext(r.Context(), "refund failed", "order_id", orderID, "request_id", reqID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
	}
}
