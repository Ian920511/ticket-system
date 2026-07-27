package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"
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

	// Amount check, before any write. Without it the only thing standing behind
	// the money path is the HMAC: a correctly-signed event claiming any figure
	// at all would confirm the reservation and move the stock, because
	// event.AmountCents was recorded verbatim and never compared with anything.
	// A signature proves origin, not that the payload agrees with what was
	// actually ordered.
	//
	// Reading orders.amount_cents separately is check-then-act, which is safe
	// here specifically because that column is immutable once the order exists:
	// Checkout snapshots it on insert and its ON CONFLICT branch preserves it
	// verbatim on every repeat, so there is no writer to race. (Contrast
	// ReconcileCounters, where the value read *was* concurrently mutable — see
	// docs/decisions.md Decision 27's addendum.)
	//
	// Applied to every event type, including refunds: this system only supports
	// full refunds — recordRefundedPayment releases the whole quantity — so a
	// partial-refund amount is something it cannot represent, and accepting one
	// silently would be worse than refusing it. Partial refunds would need
	// explicit support before this check could be relaxed.
	var orderAmount int64
	err = tx.QueryRowContext(ctx,
		`SELECT amount_cents FROM orders WHERE id = $1`, event.OrderID,
	).Scan(&orderAmount)
	if err != nil {
		if err == sql.ErrNoRows {
			// Unknown order. Previously this surfaced further down as a foreign
			// key violation; naming it here changes the message, not the
			// outcome, and it stays a system error rather than a business one.
			err = fmt.Errorf("%w: order %d", appErr.ErrOrderNotFound, event.OrderID)
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return false, false, err
	}
	if orderAmount != event.AmountCents {
		err := fmt.Errorf("%w: order %d is %d, event carries %d",
			appErr.ErrPaymentAmountMismatch, event.OrderID, orderAmount, event.AmountCents)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		// Returning before the INSERT (and rolling back regardless) leaves
		// provider_payment_id unclaimed, so the provider's corrected redelivery
		// of this same payment is still a first delivery rather than a replay.
		return false, false, err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO payments (order_id, provider, provider_payment_id, amount_cents, status)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (provider_payment_id) DO NOTHING
	`, event.OrderID, event.Provider, event.ProviderPaymentID, event.AmountCents, event.PaymentStatus)
	if err != nil {
		// idx_payments_order_succeeded: a *different* payment succeeded for an
		// order that already has one. The ON CONFLICT arbiter above only covers
		// provider_payment_id, so this surfaces as an error rather than being
		// absorbed — which is correct, because it is not a redelivery of a
		// payment we have seen, it is a second charge.
		//
		// Named rather than left as a raw driver error so it becomes a 409 with
		// a metric instead of a 500 the provider retries forever. The
		// transaction rolls back with it, so no payments row is written and the
		// order keeps whatever state it already had.
		if pqErr, ok := err.(*pq.Error); ok &&
			pqErr.Code == "23505" && pqErr.Constraint == "idx_payments_order_succeeded" {
			err = fmt.Errorf("%w: order %d, incoming payment %s",
				appErr.ErrDuplicateSucceededPayment, event.OrderID, event.ProviderPaymentID)
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return false, false, err
		}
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

	switch event.PaymentStatus {
	case PaymentStatusSucceeded:
		return recordSucceededPayment(ctx, tx, span, event.OrderID)
	case PaymentStatusRefunded:
		return recordRefundedPayment(ctx, tx, span, event.OrderID)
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

// recordSucceededPayment confirms the reservation tied to orderID and moves
// its stock from active to confirmed, then marks the order paid — all in the
// caller's transaction. See docs/decisions.md Decision 24 for why the
// reservation guard is order-status-aware (not just reservation-status) and
// why a post-confirm loss of the orders guard must roll back the whole
// transaction instead of silently no-op'ing like the failed/refunded branch.
func recordSucceededPayment(ctx context.Context, tx *sql.Tx, span trace.Span, orderID int64) (recorded bool, transitioned bool, err error) {
	var activityID, tierID, quantity int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'confirmed'
		WHERE id = (SELECT reservation_id FROM orders WHERE id = $1 AND status = 'pending_payment')
		  AND status = 'active'
		RETURNING activity_id, tier_id, quantity
	`, orderID).Scan(&activityID, &tierID, &quantity)
	if err != nil {
		if err == sql.ErrNoRows {
			// Lost the race, or the order already left pending_payment: the
			// batch worker already expired it, the user cancelled mid-checkout
			// (known gap, Decision 22), or an earlier payment attempt on this
			// order already resolved it (Decision 24 — e.g. a decline
			// followed by a successful retry). Only a successful
			// reservation-confirm authorizes touching ticket_stock or orders,
			// so this is a deliberate no-op, not an error.
			if cerr := tx.Commit(); cerr != nil {
				span.RecordError(cerr)
				span.SetStatus(codes.Error, cerr.Error())
				return true, false, cerr
			}
			return true, false, nil
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}

	if err := confirmTicketStock(ctx, tx, activityID, tierID, quantity); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE orders SET status = 'paid' WHERE id = $1 AND status = 'pending_payment'`,
		orderID,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		// The order left pending_payment between the precondition read above
		// and here (a concurrent event on a different payment attempt for
		// this same order won first). Roll back the reservation-confirm and
		// stock adjustment already made in this transaction rather than
		// strand a confirmed reservation on an order that can never reach
		// paid — the redelivered event will retry cleanly, since the
		// precondition subquery above will then correctly exclude it.
		err = fmt.Errorf("%w: order %d", appErr.ErrOrderAlreadyResolved, orderID)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}
	return true, true, nil
}

// recordRefundedPayment cancels the reservation tied to orderID and reverses
// its stock from confirmed back to available, then marks the order
// refunded — all in the caller's transaction. Mirror image of
// recordSucceededPayment: the reservation guard is order-status-aware for
// the same reason (see Decision 24), and a post-cancel loss of the orders
// guard rolls back the whole transaction rather than silently no-op'ing.
func recordRefundedPayment(ctx context.Context, tx *sql.Tx, span trace.Span, orderID int64) (recorded bool, transitioned bool, err error) {
	var activityID, tierID, quantity int64
	var userID uuid.UUID
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'cancelled'
		WHERE id = (SELECT reservation_id FROM orders WHERE id = $1 AND status = 'paid')
		  AND status = 'confirmed'
		RETURNING activity_id, tier_id, user_id, quantity
	`, orderID).Scan(&activityID, &tierID, &userID, &quantity)
	if err != nil {
		if err == sql.ErrNoRows {
			// The order already left 'paid' (an earlier refund event already
			// resolved it) or the reservation already left 'confirmed'.
			// Deliberate no-op — this is the double-refund idempotency path.
			if cerr := tx.Commit(); cerr != nil {
				span.RecordError(cerr)
				span.SetStatus(codes.Error, cerr.Error())
				return true, false, cerr
			}
			return true, false, nil
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}

	if err := releaseConfirmedTicketStock(ctx, tx, activityID, tierID, quantity); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}

	// Release the per-user purchase-limit counter (harmless no-op if this
	// activity has no configured limit — see ReservationRepo.CreateReservation;
	// a zero-row result here is the expected common case, not an error).
	if _, err := tx.ExecContext(ctx, `
		UPDATE user_activity_ticket_counts
		SET reserved_quantity = reserved_quantity - $3
		WHERE user_id = $1 AND activity_id = $2 AND reserved_quantity >= $3
	`, userID, activityID, quantity); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE orders SET status = 'refunded' WHERE id = $1 AND status = 'paid'`,
		orderID,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		// The order left 'paid' between the precondition read above and here.
		// Roll back the reservation-cancel and stock adjustment already made
		// in this transaction rather than strand a cancelled reservation on
		// an order that never reaches refunded — the redelivered event will
		// retry cleanly, since the precondition subquery above will then
		// correctly exclude it.
		err = fmt.Errorf("%w: order %d", appErr.ErrOrderAlreadyResolved, orderID)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return true, false, err
	}
	return true, true, nil
}
