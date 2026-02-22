package service

import (
	"context"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"time"

	"github.com/google/uuid"
)

type OrderService struct {
	queue           queue.Queue
	reservationRepo *repository.ReservationRepo
	reservationTTL  time.Duration
}

func NewOrderService(
	queue queue.Queue,
	reservationRepo *repository.ReservationRepo,
	reservationTTL time.Duration,
) *OrderService {
	return &OrderService{
		queue:           queue,
		reservationRepo: reservationRepo,
		reservationTTL:  reservationTTL,
	}
}

func (s *OrderService) CreateOrder(ctx context.Context, activityID int64, userID uuid.UUID) (uuid.UUID, error) {
	token, err := s.queue.Enqueue(ctx, userID.String())
	if err != nil {
		return uuid.Nil, err
	}

	if err := s.queue.WaitTurn(ctx, token); err != nil {
		return uuid.Nil, err
	}

	defer s.queue.Leave(token)

	return s.reservationRepo.CreateReservation(ctx, activityID, userID, s.reservationTTL)
}
