package http

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/payment"
	"ticket-system/internal/repository"
	"ticket-system/internal/validator"
)

// retryAfterSeconds is the Retry-After header value on 429 responses. The
// server-side retry budget has already been spent when a 429 is returned, so
// further waiting is externalized to the client.
const retryAfterSeconds = "1"

type reservationService interface {
	CreateReservation(ctx context.Context, activityID int64, tierID int64, userID uuid.UUID, quantity int64) (uuid.UUID, error)
	ConfirmReservation(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) error
	GetReservation(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) (*repository.Reservation, error)
	CancelReservation(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) error
	Checkout(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID, idempotencyKey *uuid.UUID) (repository.CheckoutResult, payment.PaymentIntent, error)
}

type ReservationHandler struct {
	svc            reservationService
	requestTimeout time.Duration
	logger         *slog.Logger
}

func NewReservationHandler(svc reservationService, requestTimeout time.Duration, logger *slog.Logger) *ReservationHandler {
	return &ReservationHandler{
		svc:            svc,
		requestTimeout: requestTimeout,
		logger:         logger.With("handler", "reservation"),
	}
}

// requestCtx derives the per-request deadline for create/confirm. The server
// Read/Write timeouts only bound the connection; this bounds the work.
// A non-positive timeout disables the deadline.
func (h *ReservationHandler) requestCtx(r *http.Request) (context.Context, context.CancelFunc) {
	if h.requestTimeout <= 0 {
		return r.Context(), func() {}
	}
	return context.WithTimeout(r.Context(), h.requestTimeout)
}

// CreateReservationRequest is the request body for POST /reservations.
type CreateReservationRequest struct {
	ActivityID int64 `json:"activity_id" example:"1"`
	TierID     int64 `json:"tier_id" example:"1"`
	Quantity   int64 `json:"quantity" example:"2"`
}

// CreateReservationResponse is the response body for POST /reservations.
type CreateReservationResponse struct {
	ReservationID string `json:"reservation_id" example:"550e8400-e29b-41d4-a716-446655440000"`
}

// CreateReservation creates a new pending reservation for an activity.
//
//	@Summary		Create reservation
//	@Description	Enqueues the authenticated user and creates a pending reservation. Must be confirmed within the TTL.
//	@Tags			reservations
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateReservationRequest	true	"Activity, tier, and quantity to reserve"
//	@Success		201		{object}	CreateReservationResponse
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Unauthorized"
//	@Failure		403		{object}	ErrorResponse	"Forbidden / user banned"
//	@Failure		408		{object}	ErrorResponse	"Queue timeout or request timed out"
//	@Failure		409		{object}	ErrorResponse	"Sold out / already purchased / already in queue / purchase limit exceeded"
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Queue full or retry exceeded"
//	@Header			429		{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Failure		503		{object}	ErrorResponse	"Queue closed, service shutting down"
//	@Router			/reservations [post]
func (h *ReservationHandler) CreateReservation(w http.ResponseWriter, r *http.Request) {
	var req CreateReservationRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}

	if err := validator.PositiveInt64(req.ActivityID); err != nil {
		writeError(w, "invalid activity_id", http.StatusBadRequest)
		return
	}

	if err := validator.PositiveInt64(req.TierID); err != nil {
		writeError(w, "invalid tier_id", http.StatusBadRequest)
		return
	}

	if err := validator.PositiveInt64(req.Quantity); err != nil {
		writeError(w, "invalid quantity", http.StatusBadRequest)
		return
	}

	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx, cancel := h.requestCtx(r)
	defer cancel()
	id, err := h.svc.CreateReservation(ctx, req.ActivityID, req.TierID, user.ID, req.Quantity)
	if err != nil {
		reqID := chimiddleware.GetReqID(r.Context())

		switch {
		case errors.Is(err, appErr.ErrRetryExceed):
			h.logger.WarnContext(r.Context(), "retry exhausted", "activity_id", req.ActivityID, "request_id", reqID)
			w.Header().Set("Retry-After", retryAfterSeconds)
			writeError(w, "service busy, please try again later", http.StatusTooManyRequests)

		case errors.Is(err, appErr.ErrQueueFull):
			h.logger.WarnContext(r.Context(), "queue full", "activity_id", req.ActivityID, "request_id", reqID)
			w.Header().Set("Retry-After", retryAfterSeconds)
			writeError(w, "queue full", http.StatusTooManyRequests)

		case errors.Is(err, appErr.ErrQueueTimeout):
			h.logger.WarnContext(r.Context(), "queue timeout", "activity_id", req.ActivityID, "request_id", reqID)
			writeError(w, "queue timeout", http.StatusRequestTimeout)

		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			// Request-level budget spent (REQUEST_TIMEOUT) or client gone.
			h.logger.WarnContext(r.Context(), "request timed out", "activity_id", req.ActivityID, "request_id", reqID)
			writeRequestTimedOut(w)

		case errors.Is(err, appErr.ErrSoldOut):
			h.logger.WarnContext(r.Context(), "sold out", "activity_id", req.ActivityID, "request_id", reqID)
			writeError(w, "sold out", http.StatusConflict)

		case errors.Is(err, appErr.ErrAlreadyPurchased):
			h.logger.WarnContext(r.Context(), "already purchased", "activity_id", req.ActivityID, "request_id", reqID)
			writeError(w, "already purchased a ticket for this activity", http.StatusConflict)

		case errors.Is(err, appErr.ErrPurchaseLimitExceeded):
			h.logger.WarnContext(r.Context(), "purchase limit exceeded", "activity_id", req.ActivityID, "request_id", reqID)
			writeError(w, "purchase would exceed the per-user ticket limit for this activity", http.StatusConflict)

		case errors.Is(err, appErr.ErrAlreadyInQueue):
			h.logger.WarnContext(r.Context(), "already in queue", "activity_id", req.ActivityID, "request_id", reqID)
			writeError(w, "already in queue", http.StatusConflict)

		case errors.Is(err, appErr.ErrForbidden):
			h.logger.WarnContext(r.Context(), "user record missing during create reservation ban check", "activity_id", req.ActivityID, "user_id", user.ID, "request_id", reqID)
			writeForbidden(w)

		case errors.Is(err, appErr.ErrUserBanned):
			h.logger.WarnContext(r.Context(), "banned user attempted create reservation", "activity_id", req.ActivityID, "request_id", reqID)
			writeForbidden(w)

		case errors.Is(err, appErr.ErrQueueClosed):
			h.logger.WarnContext(r.Context(), "queue closed", "activity_id", req.ActivityID, "request_id", reqID)
			writeError(w, "queue closed", http.StatusServiceUnavailable)

		case requestTimedOut(ctx):
			h.logger.WarnContext(r.Context(), "request timed out", "activity_id", req.ActivityID, "request_id", reqID)
			writeRequestTimedOut(w)

		default:
			h.logger.ErrorContext(r.Context(), "create reservation failed", "activity_id", req.ActivityID, "request_id", reqID, "error", err)
			writeError(w, "internal error", http.StatusInternalServerError)
		}

		return
	}

	writeJSON(w, http.StatusCreated, CreateReservationResponse{ReservationID: id.String()})
}

// ConfirmReservation confirms a pending reservation and creates an order.
//
//	@Summary		Confirm reservation
//	@Description	Confirms a pending reservation identified by its UUID. The reservation must not have expired.
//	@Tags			reservations
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string				true	"Reservation UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		200	"OK"
//	@Failure		400	{object}	ErrorResponse	"Invalid reservation id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Reservation belongs to a different user"
//	@Failure		404	{object}	ErrorResponse	"Reservation not found"
//	@Failure		408	{object}	ErrorResponse	"Request timed out"
//	@Failure		410	{object}	ErrorResponse	"Reservation expired or already confirmed"
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/reservations/{id}/confirm [post]
func (h *ReservationHandler) ConfirmReservation(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	reservationID, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, "invalid reservation id", http.StatusBadRequest)
		return
	}

	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx, cancel := h.requestCtx(r)
	defer cancel()
	err = h.svc.ConfirmReservation(ctx, reservationID, user.ID)

	reqID := chimiddleware.GetReqID(r.Context())

	switch {
	case err == nil:
		w.WriteHeader(http.StatusOK)

	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// Request-level budget spent (REQUEST_TIMEOUT) or client gone.
		h.logger.WarnContext(r.Context(), "request timed out", "reservation_id", reservationID, "request_id", reqID)
		writeRequestTimedOut(w)

	case errors.Is(err, appErr.ErrReservationNotFound):
		h.logger.WarnContext(r.Context(), "reservation not found", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation not found", http.StatusNotFound)

	case errors.Is(err, appErr.ErrForbidden):
		h.logger.WarnContext(r.Context(), "reservation owned by different user", "reservation_id", reservationID, "request_id", reqID)
		writeForbidden(w)

	case errors.Is(err, appErr.ErrUserBanned):
		h.logger.WarnContext(r.Context(), "banned user attempted confirm", "reservation_id", reservationID, "request_id", reqID)
		writeForbidden(w)

	case errors.Is(err, appErr.ErrReservationAlreadyConfirmed):
		h.logger.WarnContext(r.Context(), "reservation already confirmed", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation already confirmed", http.StatusConflict)

	case errors.Is(err, appErr.ErrReservationExpired):
		h.logger.WarnContext(r.Context(), "reservation expired", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation expired", http.StatusGone)

	case errors.Is(err, appErr.ErrReservationCancelled):
		h.logger.WarnContext(r.Context(), "reservation already cancelled", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation already cancelled", http.StatusGone)

	case errors.Is(err, appErr.ErrActiveReservationsDrift):
		h.logger.ErrorContext(r.Context(), "stock drift on confirm", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "internal error", http.StatusInternalServerError)

	case requestTimedOut(ctx):
		h.logger.WarnContext(r.Context(), "request timed out", "reservation_id", reservationID, "request_id", reqID)
		writeRequestTimedOut(w)

	default:
		h.logger.ErrorContext(r.Context(), "confirm reservation failed", "reservation_id", reservationID, "request_id", reqID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
	}
}

// CheckoutResponse is the response body for POST /reservations/{id}/checkout.
type CheckoutResponse struct {
	OrderID         int64  `json:"order_id" example:"42"`
	ReservationID   string `json:"reservation_id" example:"550e8400-e29b-41d4-a716-446655440000"`
	Status          string `json:"status" example:"pending_payment"`
	TierID          int64  `json:"tier_id" example:"1"`
	AmountCents     int64  `json:"amount_cents" example:"150000"`
	Currency        string `json:"currency" example:"TWD"`
	Quantity        int64  `json:"quantity" example:"2"`
	PaymentIntentID string `json:"payment_intent_id" example:"pi_mock_..."`
	PaymentStatus   string `json:"payment_status" example:"pending"`
}

// Checkout extends a reservation into a payment window and creates (or,
// idempotently, fetches) its pending_payment order, then requests a payment
// intent from the configured provider.
//
//	@Summary		Checkout reservation
//	@Description	Extends the reservation's payment window and creates a pending_payment order, then requests a payment intent. Idempotent for the same reservation.
//	@Tags			reservations
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string				true	"Reservation UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		201	{object}	CheckoutResponse
//	@Failure		400	{object}	ErrorResponse	"Invalid reservation id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Reservation belongs to a different user"
//	@Failure		404	{object}	ErrorResponse	"Reservation not found"
//	@Failure		408	{object}	ErrorResponse	"Request timed out"
//	@Failure		409	{object}	ErrorResponse	"Reservation already confirmed"
//	@Failure		410	{object}	ErrorResponse	"Reservation expired or already cancelled"
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Failure		502	{object}	ErrorResponse	"Payment provider unavailable"
//	@Router			/reservations/{id}/checkout [post]
func (h *ReservationHandler) Checkout(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	reservationID, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, "invalid reservation id", http.StatusBadRequest)
		return
	}

	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Empty/absent header = feature unused, silently fine. Non-empty but
	// unparseable = the client actively wanted idempotency protection and
	// failed to produce a valid key — worth a 400, not a silent downgrade
	// that could mask a client-side bug.
	var idempotencyKey *uuid.UUID
	if raw := r.Header.Get("Idempotency-Key"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			writeError(w, "invalid Idempotency-Key header", http.StatusBadRequest)
			return
		}
		idempotencyKey = &parsed
	}

	ctx, cancel := h.requestCtx(r)
	defer cancel()
	result, intent, err := h.svc.Checkout(ctx, reservationID, user.ID, idempotencyKey)
	reqID := chimiddleware.GetReqID(r.Context())

	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, CheckoutResponse{
			OrderID:         result.OrderID,
			ReservationID:   reservationID.String(),
			Status:          result.Status,
			TierID:          result.TierID,
			AmountCents:     result.AmountCents,
			Currency:        result.Currency,
			Quantity:        result.Quantity,
			PaymentIntentID: intent.ID,
			PaymentStatus:   intent.Status,
		})

	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		h.logger.WarnContext(r.Context(), "request timed out", "reservation_id", reservationID, "request_id", reqID)
		writeRequestTimedOut(w)

	case errors.Is(err, appErr.ErrReservationNotFound):
		h.logger.WarnContext(r.Context(), "reservation not found", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation not found", http.StatusNotFound)

	case errors.Is(err, appErr.ErrForbidden):
		h.logger.WarnContext(r.Context(), "reservation owned by different user", "reservation_id", reservationID, "request_id", reqID)
		writeForbidden(w)

	case errors.Is(err, appErr.ErrUserBanned):
		h.logger.WarnContext(r.Context(), "banned user attempted checkout", "reservation_id", reservationID, "request_id", reqID)
		writeForbidden(w)

	case errors.Is(err, appErr.ErrReservationAlreadyConfirmed):
		h.logger.WarnContext(r.Context(), "reservation already confirmed", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation already confirmed", http.StatusConflict)

	case errors.Is(err, appErr.ErrReservationExpired):
		h.logger.WarnContext(r.Context(), "reservation expired", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation expired", http.StatusGone)

	case errors.Is(err, appErr.ErrReservationCancelled):
		h.logger.WarnContext(r.Context(), "reservation already cancelled", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation already cancelled", http.StatusGone)

	case errors.Is(err, appErr.ErrIdempotencyKeyConflict):
		h.logger.WarnContext(r.Context(), "idempotency key conflict", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "idempotency key already in use", http.StatusConflict)

	case errors.Is(err, appErr.ErrPaymentProviderUnavailable):
		h.logger.ErrorContext(r.Context(), "payment provider unavailable", "reservation_id", reservationID, "order_id", result.OrderID, "request_id", reqID, "error", err)
		writePaymentProviderUnavailable(w)

	case requestTimedOut(ctx):
		h.logger.WarnContext(r.Context(), "request timed out", "reservation_id", reservationID, "request_id", reqID)
		writeRequestTimedOut(w)

	default:
		h.logger.ErrorContext(r.Context(), "checkout failed", "reservation_id", reservationID, "request_id", reqID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
	}
}

// GetReservationResponse is the response body for GET /reservations/{id}.
type GetReservationResponse struct {
	ID         string `json:"id"`
	ActivityID int64  `json:"activity_id"`
	TierID     int64  `json:"tier_id"`
	Status     string `json:"status"`
	ExpiresAt  string `json:"expires_at"`
	CreatedAt  string `json:"created_at"`
	Quantity   int64  `json:"quantity"`
}

// GetReservation returns the details of a reservation owned by the authenticated user.
//
//	@Summary		Get reservation
//	@Description	Returns details of a reservation. Only the owning user may access it.
//	@Tags			reservations
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"Reservation UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		200	{object}	GetReservationResponse
//	@Failure		400	{object}	ErrorResponse	"Invalid reservation id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Reservation belongs to a different user"
//	@Failure		404	{object}	ErrorResponse	"Reservation not found"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/reservations/{id} [get]
func (h *ReservationHandler) GetReservation(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	reservationID, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, "invalid reservation id", http.StatusBadRequest)
		return
	}

	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx, cancel := h.requestCtx(r)
	defer cancel()

	res, err := h.svc.GetReservation(ctx, reservationID, user.ID)
	if err != nil {
		reqID := chimiddleware.GetReqID(r.Context())
		switch {
		case errors.Is(err, appErr.ErrReservationNotFound):
			h.logger.WarnContext(r.Context(), "reservation not found", "reservation_id", reservationID, "request_id", reqID)
			writeError(w, "reservation not found", http.StatusNotFound)
		case errors.Is(err, appErr.ErrForbidden):
			h.logger.WarnContext(r.Context(), "reservation owned by different user", "reservation_id", reservationID, "request_id", reqID)
			writeForbidden(w)
		case requestTimedOut(ctx):
			h.logger.WarnContext(r.Context(), "request timed out", "reservation_id", reservationID, "request_id", reqID)
			writeRequestTimedOut(w)
		default:
			h.logger.ErrorContext(r.Context(), "get reservation failed", "reservation_id", reservationID, "request_id", reqID, "error", err)
			writeError(w, "internal error", http.StatusInternalServerError)
		}
		return
	}

	writeJSON(w, http.StatusOK, GetReservationResponse{
		ID:         res.ID.String(),
		ActivityID: res.ActivityID,
		TierID:     res.TierID,
		Status:     res.Status,
		ExpiresAt:  res.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		CreatedAt:  res.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		Quantity:   res.Quantity,
	})
}

// CancelReservation cancels an active reservation.
//
//	@Summary		Cancel reservation
//	@Description	Cancels an active (pending) reservation. Confirmed reservations cannot be cancelled.
//	@Tags			reservations
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"Reservation UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		204	"No Content"
//	@Failure		400	{object}	ErrorResponse	"Invalid reservation id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Reservation belongs to a different user"
//	@Failure		404	{object}	ErrorResponse	"Reservation not found"
//	@Failure		409	{object}	ErrorResponse	"Reservation already confirmed"
//	@Failure		410	{object}	ErrorResponse	"Reservation already expired or cancelled"
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/reservations/{id} [delete]
func (h *ReservationHandler) CancelReservation(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	reservationID, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, "invalid reservation id", http.StatusBadRequest)
		return
	}

	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Cancel writes ticket_stock, so it needs the same request budget as the
	// other stock-mutating paths; without it the only bound is the server's
	// 60s WriteTimeout, which is long enough for a stalled transaction to hold
	// a pool connection and the stock row's lock well past the point the caller
	// gave up.
	ctx, cancel := h.requestCtx(r)
	defer cancel()

	err = h.svc.CancelReservation(ctx, reservationID, user.ID)

	reqID := chimiddleware.GetReqID(r.Context())

	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)

	case errors.Is(err, appErr.ErrReservationNotFound):
		h.logger.WarnContext(r.Context(), "reservation not found", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation not found", http.StatusNotFound)

	case errors.Is(err, appErr.ErrForbidden):
		h.logger.WarnContext(r.Context(), "reservation owned by different user", "reservation_id", reservationID, "request_id", reqID)
		writeForbidden(w)

	case errors.Is(err, appErr.ErrReservationAlreadyConfirmed):
		h.logger.WarnContext(r.Context(), "cannot cancel confirmed reservation", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation already confirmed", http.StatusConflict)

	case errors.Is(err, appErr.ErrReservationExpired):
		h.logger.WarnContext(r.Context(), "reservation expired", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation expired", http.StatusGone)

	case errors.Is(err, appErr.ErrReservationCancelled):
		h.logger.WarnContext(r.Context(), "reservation already cancelled", "reservation_id", reservationID, "request_id", reqID)
		writeError(w, "reservation already cancelled", http.StatusGone)

	case requestTimedOut(ctx):
		h.logger.WarnContext(r.Context(), "request timed out", "reservation_id", reservationID, "request_id", reqID)
		writeRequestTimedOut(w)

	default:
		h.logger.ErrorContext(r.Context(), "cancel reservation failed", "reservation_id", reservationID, "request_id", reqID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
	}
}
