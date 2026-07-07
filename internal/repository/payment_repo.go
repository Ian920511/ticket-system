package repository

import (
	"context"
	"database/sql"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/tracing"
)

var paymentTracer = tracing.Tracer("ticket-system/repository")

// Normalized payment outcomes, distinct from orders.status's own vocabulary:
// payments rows are only ever created once a webhook already knows the
// outcome, so there is no "pending" value here.
const (
	PaymentStatusSucceeded = "succeeded"
	PaymentStatusFailed    = "failed"
	PaymentStatusRefunded  = "refunded"
)

// orderTransition describes the order status change a given PaymentStatus
// triggers, and the precondition status it requires.
type orderTransition struct {
	newStatus   string
	guardStatus string
}

var orderTransitions = map[string]orderTransition{
	PaymentStatusSucceeded: {newStatus: "paid", guardStatus: "pending_payment"},
	PaymentStatusFailed:    {newStatus: "payment_failed", guardStatus: "pending_payment"},
	PaymentStatusRefunded:  {newStatus: "refunded", guardStatus: "paid"},
}

// WebhookEvent is the already-verified, already-normalized input to
// RecordWebhookEvent.
type WebhookEvent struct {
	OrderID           int64
	Provider          string
	ProviderPaymentID string
	AmountCents       int64
	PaymentStatus     string // one of the PaymentStatus* constants
}

type PaymentRepo struct {
	db *sql.DB
}

func NewPaymentRepo(db *sql.DB) *PaymentRepo {
	return &PaymentRepo{db: db}
}

// RecordWebhookEvent idempotently records a provider webhook event and
// attempts the corresponding order status transition in one transaction.
//
// Idempotency: only the caller that wins the INSERT (via
// ON CONFLICT (provider_payment_id) DO NOTHING) proceeds to the UPDATE, so
// concurrent redeliveries of the same event transition the order at most
// once. recorded=false means this exact event was already seen (a replay);
// the caller should treat this as success, not an error.
//
// Out-of-order safety: the UPDATE's own guardStatus WHERE clause is what
// makes ordering safe, not any sequencing logic here. If an event arrives
// before its precondition holds (e.g. a refund before the payment succeeded),
// the UPDATE matches 0 rows — transitioned=false, no error, no illegal state.
// That event is then permanently dropped, not queued for retry (see
// docs/decisions.md Decision 23).
func (r *PaymentRepo) RecordWebhookEvent(ctx context.Context, event WebhookEvent) (recorded bool, transitioned bool, err error) {
	ctx, span := paymentTracer.Start(ctx, "PaymentRepo.RecordWebhookEvent",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("order.id", event.OrderID),
			attribute.String("payment.status", event.PaymentStatus),
		),
	)
	defer span.End()

	transition, ok := orderTransitions[event.PaymentStatus]
	if !ok {
		err := fmt.Errorf("%w: unrecognized payment status %q", appErr.ErrInternalError, event.PaymentStatus)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return false, false, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return false, false, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO payments (order_id, provider, provider_payment_id, amount_cents, status)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (provider_payment_id) DO NOTHING
	`, event.OrderID, event.Provider, event.ProviderPaymentID, event.AmountCents, event.PaymentStatus)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return false, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Replay: an earlier delivery already recorded this provider_payment_id
		// and already ran (or correctly skipped) the transition below.
		// Re-running the conditional UPDATE here would only ever no-op, so
		// skip it entirely rather than doing pointless DB work.
		if err := tx.Commit(); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return false, false, err
		}
		return false, false, nil
	}

	res2, err := tx.ExecContext(ctx,
		`UPDATE orders SET status = $2 WHERE id = $1 AND status = $3`,
		event.OrderID, transition.newStatus, transition.guardStatus,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}
	rows, _ := res2.RowsAffected()

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}
	return true, rows == 1, nil
}
