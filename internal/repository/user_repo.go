package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/tracing"
)

var userTracer = tracing.Tracer("ticket-system/repository")

type User struct {
	ID        uuid.UUID
	Email     string
	Password  string
	Role      string
	Status    string
	CreatedAt time.Time
}

type UserReservation struct {
	ID         uuid.UUID
	ActivityID int64
	ExpiresAt  time.Time
	CreatedAt  time.Time
}

type UserOrder struct {
	ID         int64
	ActivityID int64
	CreatedAt  time.Time
}

type UserRepo struct {
	db *sql.DB
}

func NewUserRepo(db *sql.DB) *UserRepo {
	return &UserRepo{db: db}
}

func (r *UserRepo) CreateUser(ctx context.Context, email, password, role string) (*User, error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.CreateUser",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	id := uuid.New()
	var u User
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO users (id, email, password, role)
		VALUES ($1, $2, $3, $4)
		RETURNING id, email, password, role, status, created_at
	`, id, email, password, role).Scan(&u.ID, &u.Email, &u.Password, &u.Role, &u.Status, &u.CreatedAt)
	if err != nil {
		if pgErr, ok := err.(*pq.Error); ok && pgErr.Code == "23505" {
			span.RecordError(appErr.ErrEmailTaken)
			span.SetStatus(codes.Error, appErr.ErrEmailTaken.Error())
			return nil, appErr.ErrEmailTaken
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	return &u, nil
}

func (r *UserRepo) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.GetUserByEmail",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	var u User
	err := r.db.QueryRowContext(ctx, `
		SELECT id, email, password, role, status, created_at
		FROM users
		WHERE email = $1
	`, email).Scan(&u.ID, &u.Email, &u.Password, &u.Role, &u.Status, &u.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrUserNotFound)
			span.SetStatus(codes.Error, appErr.ErrUserNotFound.Error())
			return nil, appErr.ErrUserNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	return &u, nil
}

func (r *UserRepo) GetUserByID(ctx context.Context, id uuid.UUID) (*User, error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.GetUserByID",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", id.String()),
		),
	)
	defer span.End()

	var u User
	err := r.db.QueryRowContext(ctx, `
		SELECT id, email, password, role, status, created_at
		FROM users
		WHERE id = $1
	`, id).Scan(&u.ID, &u.Email, &u.Password, &u.Role, &u.Status, &u.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrUserNotFound)
			span.SetStatus(codes.Error, appErr.ErrUserNotFound.Error())
			return nil, appErr.ErrUserNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	return &u, nil
}

func (r *UserRepo) UpdateUserStatus(ctx context.Context, id uuid.UUID, status string) error {
	ctx, span := userTracer.Start(ctx, "UserRepo.UpdateUserStatus",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", id.String()),
			attribute.String("user.status", status),
		),
	)
	defer span.End()

	result, err := r.db.ExecContext(ctx, `
		UPDATE users SET status = $1 WHERE id = $2
	`, status, id)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		span.RecordError(appErr.ErrUserNotFound)
		span.SetStatus(codes.Error, appErr.ErrUserNotFound.Error())
		return appErr.ErrUserNotFound
	}
	return nil
}

func (r *UserRepo) GetUserStatus(ctx context.Context, id uuid.UUID) (string, error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.GetUserStatus",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	var status string
	err := r.db.QueryRowContext(ctx, `SELECT status FROM users WHERE id = $1`, id).Scan(&status)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", appErr.ErrUserNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", err
	}
	return status, nil
}

func (r *UserRepo) GetActiveReservations(ctx context.Context, userID uuid.UUID) ([]UserReservation, error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.GetActiveReservations",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, activity_id, expires_at, created_at
		FROM reservations
		WHERE user_id = $1 AND status = 'active' AND expires_at > now()
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer rows.Close()

	result := []UserReservation{}
	for rows.Next() {
		var rv UserReservation
		if err := rows.Scan(&rv.ID, &rv.ActivityID, &rv.ExpiresAt, &rv.CreatedAt); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, err
		}
		result = append(result, rv)
	}
	return result, rows.Err()
}

func (r *UserRepo) GetUserOrders(ctx context.Context, userID uuid.UUID) ([]UserOrder, error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.GetUserOrders",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, activity_id, created_at
		FROM orders
		WHERE user_id = $1
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer rows.Close()

	result := []UserOrder{}
	for rows.Next() {
		var o UserOrder
		if err := rows.Scan(&o.ID, &o.ActivityID, &o.CreatedAt); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, err
		}
		result = append(result, o)
	}
	return result, rows.Err()
}

func (r *UserRepo) ListUsers(ctx context.Context, limit, offset int) ([]*User, int, error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.ListUsers",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	var total int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&total)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, email, role, status, created_at
		FROM users
		ORDER BY created_at DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, 0, err
	}
	defer rows.Close()

	var users []*User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Email, &u.Role, &u.Status, &u.CreatedAt); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, 0, err
		}
		users = append(users, &u)
	}
	return users, total, rows.Err()
}
