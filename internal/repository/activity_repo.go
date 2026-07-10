package repository

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/tracing"
)

var activityTracer = tracing.Tracer("ticket-system/repository")

type Activity struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	PriceCents         int64  `json:"price_cents"`
	Currency           string `json:"currency"`
	TotalTickets       int    `json:"total_tickets"`
	ConfirmedTickets   int    `json:"confirmed_tickets"`
	ActiveReservations int    `json:"active_reservations"`
	AvailableTickets   int    `json:"available_tickets"`
}

type ActivityRepo struct {
	db *sql.DB
}

func NewActivityRepo(db *sql.DB) *ActivityRepo {
	return &ActivityRepo{db: db}
}

func (r *ActivityRepo) CreateActivity(ctx context.Context, name string, totalTickets int, priceCents int64, currency string) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.CreateActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer tx.Rollback()

	var id int64
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO activities (name, price_cents, currency) VALUES ($1, $2, $3) RETURNING id`,
		name, priceCents, currency,
	).Scan(&id); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ticket_stock (activity_id, total_quantity) VALUES ($1, $2)`,
		id, totalTickets,
	); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	a := &Activity{
		ID:                 id,
		Name:               name,
		PriceCents:         priceCents,
		Currency:           currency,
		TotalTickets:       totalTickets,
		ConfirmedTickets:   0,
		ActiveReservations: 0,
		AvailableTickets:   totalTickets,
	}
	return a, nil
}

func (r *ActivityRepo) UpdateActivity(ctx context.Context, id int64, name string, totalTickets int, priceCents int64, currency string) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.UpdateActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("activity.id", id),
		),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE activities SET name = $2, price_cents = $3, currency = $4 WHERE id = $1`,
		id, name, priceCents, currency,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		span.RecordError(appErr.ErrActivityNotFound)
		span.SetStatus(codes.Error, appErr.ErrActivityNotFound.Error())
		return nil, appErr.ErrActivityNotFound
	}

	var a Activity
	a.ID = id
	a.Name = name
	a.PriceCents = priceCents
	a.Currency = currency
	err = tx.QueryRowContext(ctx, `
		UPDATE ticket_stock
		SET total_quantity = $2
		WHERE activity_id = $1
		RETURNING total_quantity, confirmed_quantity, active_reservations
	`, id, totalTickets).Scan(&a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations)
	if err != nil {
		if pqErr, ok := err.(*pq.Error); ok && pqErr.Code == "23514" {
			span.RecordError(appErr.ErrActivityCapacityViolation)
			span.SetStatus(codes.Error, appErr.ErrActivityCapacityViolation.Error())
			return nil, appErr.ErrActivityCapacityViolation
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
	return &a, nil
}

// ListActivities returns up to limit activities ordered by id descending
// (newest first). afterID, when non-nil, seeks to activities with id less
// than the given value (keyset pagination). The returned bool reports
// whether more activities exist beyond the returned page: it is derived by
// fetching one extra row and trimming it, rather than a separate COUNT
// query.
func (r *ActivityRepo) ListActivities(ctx context.Context, limit int, afterID *int64) ([]*Activity, bool, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.ListActivities",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	var rows *sql.Rows
	var err error
	if afterID != nil {
		rows, err = r.db.QueryContext(ctx, `
			SELECT a.id, a.name, a.price_cents, a.currency,
			       ts.total_quantity, ts.confirmed_quantity, ts.active_reservations
			FROM activities a
			JOIN ticket_stock ts ON ts.activity_id = a.id
			WHERE a.id < $1
			ORDER BY a.id DESC
			LIMIT $2
		`, *afterID, limit+1)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT a.id, a.name, a.price_cents, a.currency,
			       ts.total_quantity, ts.confirmed_quantity, ts.active_reservations
			FROM activities a
			JOIN ticket_stock ts ON ts.activity_id = a.id
			ORDER BY a.id DESC
			LIMIT $1
		`, limit+1)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, false, err
	}
	defer rows.Close()

	activities := []*Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Name, &a.PriceCents, &a.Currency, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, false, err
		}
		a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
		activities = append(activities, &a)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, false, err
	}

	hasMore := len(activities) > limit
	if hasMore {
		activities = activities[:limit]
	}
	return activities, hasMore, nil
}

func (r *ActivityRepo) GetActivity(ctx context.Context, id int64) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.GetActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("activity.id", id),
		),
	)
	defer span.End()

	var a Activity
	err := r.db.QueryRowContext(ctx, `
		SELECT a.id, a.name, a.price_cents, a.currency,
		       ts.total_quantity, ts.confirmed_quantity, ts.active_reservations
		FROM activities a
		JOIN ticket_stock ts ON ts.activity_id = a.id
		WHERE a.id = $1
	`, id).Scan(&a.ID, &a.Name, &a.PriceCents, &a.Currency, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrActivityNotFound)
			span.SetStatus(codes.Error, appErr.ErrActivityNotFound.Error())
			return nil, appErr.ErrActivityNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
	return &a, nil
}
