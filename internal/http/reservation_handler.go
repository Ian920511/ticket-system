package http

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
)

type reservationService interface {
	CreateReservation(ctx context.Context, activityID int64) (uuid.UUID, error)
	ConfirmReservation(ctx context.Context, reservationID uuid.UUID) error
}

type ReservationHandler struct {
	svc    reservationService
	logger *slog.Logger
}

func NewReservationHandler(svc reservationService, logger *slog.Logger) *ReservationHandler {
	return &ReservationHandler{
		svc:    svc,
		logger: logger.With("handler", "reservation"),
	}
}

type createReservationRequest struct {
	ActivityID int64 `json:"activity_id"`
}

type createReservationResponse struct {
	ReservationID string `json:"reservation_id"`
}

func (h *ReservationHandler) CreateReservation(w http.ResponseWriter, r *http.Request) {
	var req createReservationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.ActivityID <= 0 {
		http.Error(w, "invalid activity_id", http.StatusBadRequest)
		return
	}

	id, err := h.svc.CreateReservation(r.Context(), req.ActivityID)
	if err != nil {
		reqID := chimiddleware.GetReqID(r.Context())

		switch {
		case errors.Is(err, appErr.ErrRetryExceed):
			h.logger.WarnContext(r.Context(), "retry exhausted", "activity_id", req.ActivityID, "request_id", reqID)
			http.Error(w, "service busy, please try again later", http.StatusTooManyRequests)

		case errors.Is(err, appErr.ErrQueueFull):
			h.logger.WarnContext(r.Context(), "queue full", "activity_id", req.ActivityID, "request_id", reqID)
			http.Error(w, "queue full", http.StatusTooManyRequests)

		case errors.Is(err, appErr.ErrQueueTimeout):
			h.logger.WarnContext(r.Context(), "queue timeout", "activity_id", req.ActivityID, "request_id", reqID)
			http.Error(w, "queue timeout", http.StatusRequestTimeout)

		case errors.Is(err, appErr.ErrSoldOut):
			h.logger.WarnContext(r.Context(), "sold out", "activity_id", req.ActivityID, "request_id", reqID)
			http.Error(w, "sold out", http.StatusConflict)

		default:
			h.logger.ErrorContext(r.Context(), "create reservation failed", "activity_id", req.ActivityID, "request_id", reqID, "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)

	_ = json.NewEncoder(w).Encode(createReservationResponse{
		ReservationID: id.String(),
	})
}

func (h *ReservationHandler) ConfirmReservation(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	if idStr == "" {
		http.Error(w, "missing reservation id", http.StatusBadRequest)
		return
	}

	reservationID, err := uuid.Parse(idStr)
	if err != nil {
		http.Error(w, "invalid reservation id", http.StatusBadRequest)
		return
	}

	err = h.svc.ConfirmReservation(
		r.Context(),
		reservationID,
	)

	reqID := chimiddleware.GetReqID(r.Context())

	switch err {
	case nil:
		w.WriteHeader(http.StatusOK)

	case appErr.ErrReservationExpired:
		h.logger.WarnContext(r.Context(), "reservation expired", "reservation_id", reservationID, "request_id", reqID)
		http.Error(w, "reservation expired", http.StatusGone) // 410

	case appErr.ErrSoldOut:
		h.logger.WarnContext(r.Context(), "sold out on confirm", "reservation_id", reservationID, "request_id", reqID)
		http.Error(w, "sold out", http.StatusConflict) // 409

	default:
		h.logger.ErrorContext(r.Context(), "confirm reservation failed", "reservation_id", reservationID, "request_id", reqID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
