package service

import (
	"context"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"time"

	"github.com/google/uuid"
)

type OrderService struct {
	// repo  *repository.OrderRepo
	queue           queue.Queue
	reservationRepo *repository.ReservationRepo
	reservationTTL  time.Duration
}

func NewOrderService(
	// repo *repository.OrderRepo,
	queue queue.Queue,
	reservationRepo *repository.ReservationRepo,
	reservationTTL time.Duration,
) *OrderService {
	return &OrderService{
		// repo:  repo,
		queue:           queue,
		reservationRepo: reservationRepo,
		reservationTTL:  reservationTTL,
	}
}

func (s *OrderService) CreateOrder(ctx context.Context, activityID int) (uuid.UUID, error) {
	token, err := s.queue.Enqueue(ctx)
	if err != nil {
		return uuid.Nil, err
	}

	if err := s.queue.WaitTurn(ctx, token); err != nil {
		return uuid.Nil, err
	}

	defer s.queue.Leave(token)

	return s.reservationRepo.CreateReservation(ctx, activityID, s.reservationTTL)
}
