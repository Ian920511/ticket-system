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
