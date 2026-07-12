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

// BanUserAndRevokeTokens sets a user's status to 'banned' and revokes all of
// their active refresh tokens in the same transaction, so a banned user
// cannot silently mint a new access token via /refresh -- the only remaining
// exposure is whatever's left of their current access token's (short) TTL.
func (r *UserRepo) BanUserAndRevokeTokens(ctx context.Context, id uuid.UUID) error {
	ctx, span := userTracer.Start(ctx, "UserRepo.BanUserAndRevokeTokens",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", id.String()),
		),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `UPDATE users SET status = 'banned' WHERE id = $1`, id)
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

	if err := revokeRefreshTokensTx(ctx, tx, id, "ban"); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	return nil
}

// UpdateUserRole changes a user's role between 'user' and 'admin'. An
// admin->user transition (demotion) revokes all of the user's active refresh
// tokens in the same transaction, mirroring BanUserAndRevokeTokens;
// user->admin (promotion) revokes nothing, since an upgrade needs no
// blast-radius bound.
func (r *UserRepo) UpdateUserRole(ctx context.Context, id uuid.UUID, newRole string) error {
	ctx, span := userTracer.Start(ctx, "UserRepo.UpdateUserRole",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("user.id", id.String()),
			attribute.String("user.new_role", newRole),
		),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	defer tx.Rollback()

	var oldRole string
	err = tx.QueryRowContext(ctx, `SELECT role FROM users WHERE id = $1`, id).Scan(&oldRole)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrUserNotFound)
			span.SetStatus(codes.Error, appErr.ErrUserNotFound.Error())
			return appErr.ErrUserNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE users SET role = $2 WHERE id = $1`, id, newRole); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	if oldRole == "admin" && newRole == "user" {
		if err := revokeRefreshTokensTx(ctx, tx, id, "demotion"); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	return nil
}

// GetUserAuthState returns the user's current status and role in a single
// query -- the pair an AuthStateCache caches together, since RequireActive
// and RequireAdmin both need a fresh (or freshness-bounded) read of the same
// row.
func (r *UserRepo) GetUserAuthState(ctx context.Context, id uuid.UUID) (status, role string, err error) {
	ctx, span := userTracer.Start(ctx, "UserRepo.GetUserAuthState",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	err = r.db.QueryRowContext(ctx, `SELECT status, role FROM users WHERE id = $1`, id).Scan(&status, &role)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrUserNotFound)
			span.SetStatus(codes.Error, appErr.ErrUserNotFound.Error())
			return "", "", appErr.ErrUserNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", "", err
	}
	return status, role, nil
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

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, email, role, status, created_at, COUNT(*) OVER() AS total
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

	var total int
	users := []*User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Email, &u.Role, &u.Status, &u.CreatedAt, &total); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, 0, err
		}
		users = append(users, &u)
	}
	return users, total, rows.Err()
}
