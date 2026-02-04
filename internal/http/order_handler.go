package http

import (
	"net/http"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/service"
)

type OrderHandler struct {
	svc *service.OrderService
}

func NewOrderHandler(svc *service.OrderService) *OrderHandler {
	return &OrderHandler{svc: svc}
}

func (h *OrderHandler) CreateOrder(w http.ResponseWriter, r *http.Request) {
	activityID := 1

	err := h.svc.CreateOrder(r.Context(), activityID)

	switch err {
	case nil:
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	case appErr.ErrQueueTimeout:
		http.Error(w, "queue timeout", http.StatusRequestTimeout)
	case appErr.ErrQueueFull:
		http.Error(w, "queue full", http.StatusTooManyRequests)
	case appErr.ErrSoldOut, appErr.ErrRetryExceed:
		http.Error(w, "sold out", http.StatusConflict)
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
