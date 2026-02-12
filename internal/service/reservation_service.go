package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
)

type ReservationService struct {
	reservationRepo *repository.ReservationRepo
	queue           queue.Queue
	reservationTTL  time.Duration
}

func NewReservationService(
	reservationRepo *repository.ReservationRepo,
	queue queue.Queue,
	reservationTTL time.Duration,
) *ReservationService {
	return &ReservationService{
		reservationRepo: reservationRepo,
		queue:           queue,
		reservationTTL:  reservationTTL,
	}
}

func (s *ReservationService) CreateReservation(
	ctx context.Context,
	activityID int64,
) (uuid.UUID, error) {

	token, err := s.queue.Enqueue(ctx)
	if err != nil {
		return uuid.Nil, err
	}

	if err := s.queue.WaitTurn(ctx, token); err != nil {
		return uuid.Nil, err
	}

	defer s.queue.Leave(token)

	return s.reservationRepo.CreateReservation(
		ctx,
		int(activityID),
		s.reservationTTL,
	)
}

// ConfirmReservation consumes a reservation lease and creates an order atomically.
func (s *ReservationService) ConfirmReservation(
	ctx context.Context,
	reservationID uuid.UUID,
) error {
	return s.reservationRepo.ConfirmReservation(ctx, reservationID)
}
