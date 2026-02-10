package service

import (
	"context"

	"github.com/google/uuid"

	"ticket-system/internal/repository"
)

type ReservationService struct {
	reservationRepo *repository.ReservationRepo
}

func NewReservationService(
	reservationRepo *repository.ReservationRepo,
) *ReservationService {
	return &ReservationService{
		reservationRepo: reservationRepo,
	}
}

// ConfirmReservation consumes a reservation lease and creates an order atomically.
func (s *ReservationService) ConfirmReservation(
	ctx context.Context,
	reservationID uuid.UUID,
) error {
	return s.reservationRepo.ConfirmReservation(ctx, reservationID)
}
