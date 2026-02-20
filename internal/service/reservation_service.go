package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
	"ticket-system/internal/queue"
	"ticket-system/internal/retry"
)

// reservationRepository is the subset of repository.ReservationRepo used by ReservationService.
type reservationRepository interface {
	CreateReservation(ctx context.Context, activityID int, ttl time.Duration) (uuid.UUID, error)
	ConfirmReservation(ctx context.Context, reservationID uuid.UUID) error
}

type ReservationService struct {
	reservationRepo reservationRepository
	queue           queue.Queue
	reservationTTL  time.Duration
	retryPolicy     retry.Policy
}

func NewReservationService(
	reservationRepo reservationRepository,
	queue queue.Queue,
	reservationTTL time.Duration,
	retryPolicy retry.Policy,
) *ReservationService {
	return &ReservationService{
		reservationRepo: reservationRepo,
		queue:           queue,
		reservationTTL:  reservationTTL,
		retryPolicy:     retryPolicy,
	}
}

func (s *ReservationService) CreateReservation(
	ctx context.Context,
	activityID int64,
) (uuid.UUID, error) {
	isRetryable := func(err error) bool {
		return errors.Is(err, appErr.ErrQueueFull) || errors.Is(err, appErr.ErrQueueTimeout)
	}

	var id uuid.UUID
	err := retry.Do(ctx, s.retryPolicy, isRetryable, func() error {
		var e error
		id, e = s.attemptCreateReservation(ctx, activityID)
		return e
	})
	return id, err
}

func (s *ReservationService) attemptCreateReservation(
	ctx context.Context,
	activityID int64,
) (uuid.UUID, error) {
	token, err := s.queue.Enqueue(ctx)
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrQueueFull):
			metrics.ReservationCreateTotal.WithLabelValues("queue_full").Inc()
		case errors.Is(err, appErr.ErrQueueClosed):
			metrics.ReservationCreateTotal.WithLabelValues("queue_closed").Inc()
		default:
			metrics.ReservationCreateTotal.WithLabelValues("error").Inc()
		}
		return uuid.Nil, err
	}

	if err := s.queue.WaitTurn(ctx, token); err != nil {
		switch {
		case errors.Is(err, appErr.ErrQueueTimeout):
			metrics.ReservationCreateTotal.WithLabelValues("queue_timeout").Inc()
		case errors.Is(err, appErr.ErrQueueClosed):
			metrics.ReservationCreateTotal.WithLabelValues("queue_closed").Inc()
		default:
			metrics.ReservationCreateTotal.WithLabelValues("error").Inc()
		}
		return uuid.Nil, err
	}

	defer s.queue.Leave(token)

	id, err := s.reservationRepo.CreateReservation(ctx, int(activityID), s.reservationTTL)
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrSoldOut):
			metrics.ReservationCreateTotal.WithLabelValues("sold_out").Inc()
		default:
			metrics.ReservationCreateTotal.WithLabelValues("error").Inc()
		}
		return uuid.Nil, err
	}

	metrics.ReservationCreateTotal.WithLabelValues("success").Inc()
	return id, nil
}

// ConfirmReservation consumes a reservation lease and creates an order atomically.
func (s *ReservationService) ConfirmReservation(
	ctx context.Context,
	reservationID uuid.UUID,
) error {
	err := s.reservationRepo.ConfirmReservation(ctx, reservationID)
	switch {
	case err == nil:
		metrics.ReservationConfirmTotal.WithLabelValues("success").Inc()
	case errors.Is(err, appErr.ErrReservationExpired):
		metrics.ReservationConfirmTotal.WithLabelValues("expired").Inc()
	case errors.Is(err, appErr.ErrSoldOut):
		metrics.ReservationConfirmTotal.WithLabelValues("sold_out").Inc()
	default:
		metrics.ReservationConfirmTotal.WithLabelValues("error").Inc()
	}
	return err
}
