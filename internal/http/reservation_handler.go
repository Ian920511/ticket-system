package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
)

type reservationService interface {
	CreateReservation(ctx context.Context, activityID int64) (uuid.UUID, error)
	ConfirmReservation(ctx context.Context, reservationID uuid.UUID) error
}

type ReservationHandler struct {
	svc reservationService
}

func NewReservationHandler(svc reservationService) *ReservationHandler {
	return &ReservationHandler{svc: svc}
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

		switch {
		case errors.Is(err, appErr.ErrQueueFull):
			http.Error(w, "queue full", http.StatusTooManyRequests)

		case errors.Is(err, appErr.ErrQueueTimeout):
			http.Error(w, "queue timeout", http.StatusRequestTimeout)

		case errors.Is(err, appErr.ErrSoldOut):
			http.Error(w, "sold out", http.StatusConflict)

		default:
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

	switch err {
	case nil:
		w.WriteHeader(http.StatusOK)

	case appErr.ErrReservationExpired:
		http.Error(w, "reservation expired", http.StatusGone) // 410

	case appErr.ErrSoldOut:
		http.Error(w, "sold out", http.StatusConflict) // 409

	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
