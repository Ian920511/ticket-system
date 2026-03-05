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

func (r *ActivityRepo) CreateActivity(ctx context.Context, name string, totalTickets int) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.CreateActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	var a Activity
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO activities (name, total_tickets, confirmed_tickets, active_reservations)
		VALUES ($1, $2, 0, 0)
		RETURNING id, name, total_tickets, confirmed_tickets, active_reservations
	`, name, totalTickets).Scan(&a.ID, &a.Name, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
	return &a, nil
}

func (r *ActivityRepo) UpdateActivity(ctx context.Context, id int64, name string, totalTickets int) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.UpdateActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("activity.id", id),
		),
	)
	defer span.End()

	var a Activity
	err := r.db.QueryRowContext(ctx, `
		UPDATE activities
		SET name = $2, total_tickets = $3
		WHERE id = $1
		RETURNING id, name, total_tickets, confirmed_tickets, active_reservations
	`, id, name, totalTickets).Scan(&a.ID, &a.Name, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrActivityNotFound)
			span.SetStatus(codes.Error, appErr.ErrActivityNotFound.Error())
			return nil, appErr.ErrActivityNotFound
		}
		if pqErr, ok := err.(*pq.Error); ok && pqErr.Code == "23514" {
			span.RecordError(appErr.ErrActivityCapacityViolation)
			span.SetStatus(codes.Error, appErr.ErrActivityCapacityViolation.Error())
			return nil, appErr.ErrActivityCapacityViolation
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
	return &a, nil
}

func (r *ActivityRepo) ListActivities(ctx context.Context, limit, offset int) ([]*Activity, int, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.ListActivities",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, name, total_tickets, confirmed_tickets, active_reservations, COUNT(*) OVER() AS total
		FROM activities
		ORDER BY id DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, 0, err
	}
	defer rows.Close()

	var total int
	activities := []*Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Name, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations, &total); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, 0, err
		}
		a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
		activities = append(activities, &a)
	}
	return activities, total, rows.Err()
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
		SELECT id, name, total_tickets, confirmed_tickets, active_reservations
		FROM activities
		WHERE id = $1
	`, id).Scan(&a.ID, &a.Name, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations)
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
