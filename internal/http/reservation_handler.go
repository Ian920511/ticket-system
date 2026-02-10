package http

import (
	"net/http"

	"ticket-system/internal/service"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
)

type ReservationHandler struct {
	svc *service.ReservationService
}

func NewReservationHandler(svc *service.ReservationService) *ReservationHandler {
	return &ReservationHandler{svc: svc}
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
