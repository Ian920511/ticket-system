package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/tracing"
)

var orderTracer = tracing.Tracer("ticket-system/repository")

type Order struct {
	ID            int64      `json:"id"`
	ActivityID    int64      `json:"activity_id"`
	TierID        int64      `json:"tier_id"`
	Status        string     `json:"status"`
	AmountCents   int64      `json:"amount_cents"`
	Currency      string     `json:"currency"`
	ReservationID *uuid.UUID `json:"reservation_id"`
	CreatedAt     time.Time  `json:"created_at"`
	Quantity      int64      `json:"quantity"`
}

type OrderRepo struct {
	db *sql.DB
}

func NewOrderRepo(db *sql.DB) *OrderRepo {
	return &OrderRepo{db: db}
}

// GetOrders returns up to limit of userID's orders ordered by created_at
// descending (id descending breaks exact-timestamp ties). afterCreatedAt and
// afterID, when both non-nil, seek to orders strictly after that
// (created_at, id) pair (keyset pagination); a partial pair (only one
// non-nil) is treated as absent, i.e. first page. The returned bool reports
// whether more orders exist beyond the returned page: it is derived by
// fetching one extra row and trimming it, rather than a separate COUNT
// query.
func (r *OrderRepo) GetOrders(ctx context.Context, userID uuid.UUID, limit int, afterCreatedAt *time.Time, afterID *int64) ([]Order, bool, error) {
	ctx, span := orderTracer.Start(ctx, "OrderRepo.GetOrders",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	var rows *sql.Rows
	var err error
	if afterCreatedAt != nil && afterID != nil {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, activity_id, tier_id, status, amount_cents, currency, reservation_id, created_at, quantity
			FROM orders
			WHERE user_id = $1
			  AND (created_at, id) < ($2, $3)
			ORDER BY created_at DESC, id DESC
			LIMIT $4
		`, userID, *afterCreatedAt, *afterID, limit+1)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, activity_id, tier_id, status, amount_cents, currency, reservation_id, created_at, quantity
			FROM orders
			WHERE user_id = $1
			ORDER BY created_at DESC, id DESC
			LIMIT $2
		`, userID, limit+1)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, false, err
	}
	defer rows.Close()

	var result []Order
	for rows.Next() {
		var o Order
		if err := rows.Scan(&o.ID, &o.ActivityID, &o.TierID, &o.Status, &o.AmountCents, &o.Currency, &o.ReservationID, &o.CreatedAt, &o.Quantity); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, false, err
		}
		result = append(result, o)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, false, err
	}

	hasMore := len(result) > limit
	if hasMore {
		result = result[:limit]
	}
	if result == nil {
		result = []Order{}
	}
	return result, hasMore, nil
}

// RefundableOrder is the payment info needed to execute a refund for one order.
type RefundableOrder struct {
	ProviderPaymentID string
}

// GetRefundableOrder looks up orderID, verifying it belongs to userID and is
// currently 'paid', returning the provider_payment_id of its succeeded
// payment. A LEFT JOIN (not INNER) is deliberate: it must still find the
// orders row — to correctly report not-found vs. forbidden vs.
// not-refundable — even in the (per Decision 24, should-be-impossible) case
// where a 'paid' order has no matching succeeded payment.
func (r *OrderRepo) GetRefundableOrder(ctx context.Context, orderID int64, userID uuid.UUID) (*RefundableOrder, error) {
	ctx, span := orderTracer.Start(ctx, "OrderRepo.GetRefundableOrder",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("order.id", orderID),
		),
	)
	defer span.End()

	var ownerID uuid.UUID
	var status string
	var providerPaymentID sql.NullString
	// The join can still match more than one row, so the order is pinned rather
	// than left to the planner. One order acquiring two succeeded payments is
	// now prevented upstream — checkout passes a per-order idempotency key, so
	// repeat calls resolve to one intent instead of minting a payable second
	// one — but that guarantee lives in the provider adapter, and rows written
	// before it existed are still in the table. Refunding the oldest charge is
	// arbitrary too; being *deterministically* arbitrary is what makes the
	// behaviour testable and makes a second row show up as an unrefunded charge
	// in reconciliation rather than as a coin flip between two runs.
	err := r.db.QueryRowContext(ctx, `
		SELECT o.user_id, o.status, p.provider_payment_id
		FROM orders o
		LEFT JOIN payments p ON p.order_id = o.id AND p.status = 'succeeded'
		WHERE o.id = $1
		ORDER BY p.id
		LIMIT 1
	`, orderID).Scan(&ownerID, &status, &providerPaymentID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, appErr.ErrOrderNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if ownerID != userID {
		span.RecordError(appErr.ErrForbidden)
		span.SetStatus(codes.Error, appErr.ErrForbidden.Error())
		return nil, appErr.ErrForbidden
	}
	if status != "paid" || !providerPaymentID.Valid {
		span.RecordError(appErr.ErrOrderNotRefundable)
		span.SetStatus(codes.Error, appErr.ErrOrderNotRefundable.Error())
		return nil, appErr.ErrOrderNotRefundable
	}
	return &RefundableOrder{ProviderPaymentID: providerPaymentID.String}, nil
}
