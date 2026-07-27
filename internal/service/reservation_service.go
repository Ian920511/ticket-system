package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
	"ticket-system/internal/payment"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/retry"
	"ticket-system/internal/tracing"
)

var serviceTracer = tracing.Tracer("ticket-system/service")

// reservationRepository is the subset of repository.ReservationRepo used by ReservationService.
type reservationRepository interface {
	CreateReservation(ctx context.Context, activityID int64, tierID int64, userID uuid.UUID, ttl time.Duration, quantity int64) (uuid.UUID, error)
	ConfirmReservation(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) error
	GetReservationByID(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) (*repository.Reservation, error)
	CancelReservation(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) error
	Checkout(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID, paymentTTL, maxHold time.Duration, idempotencyKey *uuid.UUID) (repository.CheckoutResult, error)
}

// paymentProvider is the subset of payment.Provider used by ReservationService.
type paymentProvider interface {
	CreatePayment(ctx context.Context, order payment.Order) (payment.PaymentIntent, error)
}

type ReservationService struct {
	reservationRepo reservationRepository
	queue           queue.Queue
	reservationTTL  time.Duration
	retryPolicy     retry.Policy
	paymentProvider paymentProvider
	paymentTTL      time.Duration
	maxHold         time.Duration
}

func NewReservationService(
	reservationRepo reservationRepository,
	queue queue.Queue,
	reservationTTL time.Duration,
	retryPolicy retry.Policy,
	paymentProvider paymentProvider,
	paymentTTL time.Duration,
	maxHold time.Duration,
) *ReservationService {
	return &ReservationService{
		reservationRepo: reservationRepo,
		queue:           queue,
		reservationTTL:  reservationTTL,
		retryPolicy:     retryPolicy,
		paymentProvider: paymentProvider,
		paymentTTL:      paymentTTL,
		maxHold:         maxHold,
	}
}

func (s *ReservationService) CreateReservation(
	ctx context.Context,
	activityID int64,
	tierID int64,
	userID uuid.UUID,
	quantity int64,
) (uuid.UUID, error) {
	ctx, span := serviceTracer.Start(ctx, "ReservationService.CreateReservation",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.Int64("activity.id", activityID),
			attribute.Int64("tier.id", tierID),
			attribute.String("user.id", userID.String()),
			attribute.Int64("reservation.quantity", quantity),
		),
	)
	defer span.End()

	isRetryable := func(err error) bool {
		return errors.Is(err, appErr.ErrQueueFull) || errors.Is(err, appErr.ErrQueueTimeout)
	}

	var id uuid.UUID
	err := retry.Do(ctx, s.retryPolicy, isRetryable, func() error {
		var e error
		id, e = s.attemptCreateReservation(ctx, activityID, tierID, userID, quantity)
		return e
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetAttributes(attribute.String("reservation.id", id.String()))
	}
	return id, err
}

func (s *ReservationService) attemptCreateReservation(
	ctx context.Context,
	activityID int64,
	tierID int64,
	userID uuid.UUID,
	quantity int64,
) (uuid.UUID, error) {
	token, err := s.queue.Enqueue(ctx, userID.String())
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrQueueFull):
			metrics.ReservationCreateTotal.WithLabelValues("queue_full").Inc()
		case errors.Is(err, appErr.ErrQueueClosed):
			metrics.ReservationCreateTotal.WithLabelValues("queue_closed").Inc()
		case errors.Is(err, appErr.ErrAlreadyInQueue):
			metrics.ReservationCreateTotal.WithLabelValues("already_in_queue").Inc()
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

	// Mark the boundary between queue wait and DB work in the parent span.
	trace.SpanFromContext(ctx).AddEvent("queue.wait.done")

	id, err := s.reservationRepo.CreateReservation(ctx, activityID, tierID, userID, s.reservationTTL, quantity)
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrSoldOut):
			metrics.ReservationCreateTotal.WithLabelValues("sold_out").Inc()
		case errors.Is(err, appErr.ErrAlreadyPurchased):
			metrics.ReservationCreateTotal.WithLabelValues("already_purchased").Inc()
		case errors.Is(err, appErr.ErrPurchaseLimitExceeded):
			metrics.ReservationCreateTotal.WithLabelValues("purchase_limit_exceeded").Inc()
		default:
			metrics.ReservationCreateTotal.WithLabelValues("error").Inc()
		}
		return uuid.Nil, err
	}

	metrics.ReservationCreateTotal.WithLabelValues("success").Inc()
	return id, nil
}

func (s *ReservationService) GetReservation(
	ctx context.Context,
	reservationID uuid.UUID,
	userID uuid.UUID,
) (*repository.Reservation, error) {
	ctx, span := serviceTracer.Start(ctx, "ReservationService.GetReservation",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	res, err := s.reservationRepo.GetReservationByID(ctx, reservationID, userID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	return res, nil
}

func (s *ReservationService) CancelReservation(
	ctx context.Context,
	reservationID uuid.UUID,
	userID uuid.UUID,
) error {
	ctx, span := serviceTracer.Start(ctx, "ReservationService.CancelReservation",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	err := s.reservationRepo.CancelReservation(ctx, reservationID, userID)
	switch {
	case err == nil:
		metrics.ReservationCancelTotal.WithLabelValues("success").Inc()
	case errors.Is(err, appErr.ErrReservationAlreadyConfirmed):
		metrics.ReservationCancelTotal.WithLabelValues("already_confirmed").Inc()
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	case errors.Is(err, appErr.ErrReservationExpired):
		metrics.ReservationCancelTotal.WithLabelValues("expired").Inc()
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	case errors.Is(err, appErr.ErrReservationCancelled):
		metrics.ReservationCancelTotal.WithLabelValues("already_cancelled").Inc()
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	default:
		metrics.ReservationCancelTotal.WithLabelValues("error").Inc()
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

// Checkout extends the reservation into a payment window and creates (or,
// idempotently, fetches) a pending_payment order, then calls the payment
// provider strictly after the repo's transaction has committed (CLAUDE.md:
// no external calls inside a DB transaction).
func (s *ReservationService) Checkout(
	ctx context.Context,
	reservationID uuid.UUID,
	userID uuid.UUID,
	idempotencyKey *uuid.UUID,
) (repository.CheckoutResult, payment.PaymentIntent, error) {
	ctx, span := serviceTracer.Start(ctx, "ReservationService.Checkout",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	result, err := s.reservationRepo.Checkout(ctx, reservationID, userID, s.paymentTTL, s.maxHold, idempotencyKey)
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrReservationExpired):
			metrics.CheckoutTotal.WithLabelValues("expired").Inc()
		case errors.Is(err, appErr.ErrReservationAlreadyConfirmed):
			metrics.CheckoutTotal.WithLabelValues("already_confirmed").Inc()
		case errors.Is(err, appErr.ErrReservationCancelled):
			metrics.CheckoutTotal.WithLabelValues("already_cancelled").Inc()
		case errors.Is(err, appErr.ErrReservationNotFound):
			metrics.CheckoutTotal.WithLabelValues("not_found").Inc()
		case errors.Is(err, appErr.ErrForbidden):
			metrics.CheckoutTotal.WithLabelValues("forbidden").Inc()
		case errors.Is(err, appErr.ErrUserBanned):
			metrics.CheckoutTotal.WithLabelValues("banned").Inc()
		case errors.Is(err, appErr.ErrIdempotencyKeyConflict):
			metrics.CheckoutTotal.WithLabelValues("idempotency_conflict").Inc()
		default:
			metrics.CheckoutTotal.WithLabelValues("error").Inc()
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return repository.CheckoutResult{}, payment.PaymentIntent{}, err
	}

	// Keyed on the order, which is the unit checkout is idempotent over: the
	// repo call above returns the same order row for every repeat, so keying
	// on it makes the provider call idempotent over exactly the same thing.
	// Without it each repeat minted another payable intent for one order —
	// checkout being safe to retry is what made that reachable, since a client
	// that retries after a timeout has no way to know an intent already exists.
	//
	// Not the caller's Idempotency-Key header: that is optional, so it would
	// leave the guarantee up to the client.
	intent, perr := s.paymentProvider.CreatePayment(ctx, payment.Order{
		OrderID:        result.OrderID,
		ReservationID:  reservationID,
		UserID:         userID,
		AmountCents:    result.AmountCents,
		Currency:       result.Currency,
		IdempotencyKey: fmt.Sprintf("order-%d", result.OrderID),
	})
	if perr != nil {
		metrics.CheckoutTotal.WithLabelValues("provider_error").Inc()
		wrapped := fmt.Errorf("%w: %v", appErr.ErrPaymentProviderUnavailable, perr)
		span.RecordError(wrapped)
		span.SetStatus(codes.Error, wrapped.Error())
		// result is intentionally not zeroed: the DB order already exists and
		// committed, so the handler can still log order_id for correlation.
		// The client can safely retry checkout — idempotent — which
		// re-attempts only the provider call.
		return result, payment.PaymentIntent{}, wrapped
	}

	metrics.CheckoutTotal.WithLabelValues("success").Inc()
	return result, intent, nil
}

// ConfirmReservation consumes a reservation lease and creates an order atomically.
func (s *ReservationService) ConfirmReservation(
	ctx context.Context,
	reservationID uuid.UUID,
	userID uuid.UUID,
) error {
	ctx, span := serviceTracer.Start(ctx, "ReservationService.ConfirmReservation",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	err := s.reservationRepo.ConfirmReservation(ctx, reservationID, userID)
	switch {
	case err == nil:
		metrics.ReservationConfirmTotal.WithLabelValues("success").Inc()
	case errors.Is(err, appErr.ErrReservationExpired):
		metrics.ReservationConfirmTotal.WithLabelValues("expired").Inc()
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	case errors.Is(err, appErr.ErrActiveReservationsDrift):
		metrics.ReservationConfirmTotal.WithLabelValues("drift").Inc()
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	default:
		metrics.ReservationConfirmTotal.WithLabelValues("error").Inc()
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}
