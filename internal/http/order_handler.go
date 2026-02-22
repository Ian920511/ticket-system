package http

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/service"
	"ticket-system/internal/validator"
)

type OrderHandler struct {
	svc *service.OrderService
}

func NewOrderHandler(svc *service.OrderService) *OrderHandler {
	return &OrderHandler{svc: svc}
}

type createOrderRequest struct {
	ActivityID int64 `json:"activity_id"`
}

type createOrderResponse struct {
	ReservationID string `json:"reservation_id"`
}

func (h *OrderHandler) CreateOrder(w http.ResponseWriter, r *http.Request) {
	var req createOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if err := validator.PositiveInt64(req.ActivityID); err != nil {
		writeError(w, "invalid activity_id", http.StatusBadRequest)
		return
	}

	reservationID, err := h.svc.CreateOrder(r.Context(), req.ActivityID, uuid.Nil)

	switch err {
	case nil:
		writeJSON(w, http.StatusCreated, createOrderResponse{ReservationID: reservationID.String()})

	case appErr.ErrQueueFull:
		writeError(w, "queue full", http.StatusTooManyRequests)

	case appErr.ErrQueueTimeout:
		writeError(w, "queue timeout", http.StatusRequestTimeout)

	case appErr.ErrSoldOut:
		writeError(w, "sold out", http.StatusConflict)

	default:
		writeError(w, "internal error", http.StatusInternalServerError)
	}
}
