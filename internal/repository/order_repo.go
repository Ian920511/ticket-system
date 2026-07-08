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
	Status        string     `json:"status"`
	AmountCents   int64      `json:"amount_cents"`
	Currency      string     `json:"currency"`
	ReservationID *uuid.UUID `json:"reservation_id"`
	CreatedAt     time.Time  `json:"created_at"`
}

type OrderRepo struct {
	db *sql.DB
}

func NewOrderRepo(db *sql.DB) *OrderRepo {
	return &OrderRepo{db: db}
}

func (r *OrderRepo) GetOrders(ctx context.Context, userID uuid.UUID, limit, offset int) ([]Order, int, error) {
	ctx, span := orderTracer.Start(ctx, "OrderRepo.GetOrders",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, activity_id, status, amount_cents, currency, reservation_id, created_at,
		       COUNT(*) OVER() AS total
		FROM orders
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit, offset)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, 0, err
	}
	defer rows.Close()

	var result []Order
	var total int
	for rows.Next() {
		var o Order
		if err := rows.Scan(&o.ID, &o.ActivityID, &o.Status, &o.AmountCents, &o.Currency, &o.ReservationID, &o.CreatedAt, &total); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, 0, err
		}
		result = append(result, o)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, 0, err
	}
	if result == nil {
		result = []Order{}
	}
	return result, total, nil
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
	err := r.db.QueryRowContext(ctx, `
		SELECT o.user_id, o.status, p.provider_payment_id
		FROM orders o
		LEFT JOIN payments p ON p.order_id = o.id AND p.status = 'succeeded'
		WHERE o.id = $1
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
