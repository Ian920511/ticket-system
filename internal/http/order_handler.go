package http

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/service"
)

type OrderHandler struct {
	svc *service.OrderService
}

func NewOrderHandler(svc *service.OrderService) *OrderHandler {
	return &OrderHandler{svc: svc}
}

type createOrderRequest struct {
	ActivityID int `json:"activity_id"`
}

type createOrderResponse struct {
	ReservationID string `json:"reservation_id"`
}

func (h *OrderHandler) CreateOrder(w http.ResponseWriter, r *http.Request) {
	var req createOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.ActivityID <= 0 {
		http.Error(w, "invalid activity_id", http.StatusBadRequest)
		return
	}

	reservationID, err := h.svc.CreateOrder(
		r.Context(),
		req.ActivityID,
		uuid.Nil,
	)

	switch err {
	case nil:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(createOrderResponse{
			ReservationID: reservationID.String(),
		})

	case appErr.ErrQueueFull:
		http.Error(w, "queue full", http.StatusTooManyRequests)

	case appErr.ErrQueueTimeout:
		http.Error(w, "queue timeout", http.StatusRequestTimeout)

	case appErr.ErrSoldOut:
		http.Error(w, "sold out", http.StatusConflict)

	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
