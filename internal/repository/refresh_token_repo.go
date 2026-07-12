package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/tracing"
)

var refreshTokenTracer = tracing.Tracer("ticket-system/repository")

type RefreshTokenRepo struct {
	db *sql.DB
}

func NewRefreshTokenRepo(db *sql.DB) *RefreshTokenRepo {
	return &RefreshTokenRepo{db: db}
}

// RotationResult is returned by RotateToken on a successful rotation. Role
// and Email come from a fresh DB read (not a carried-over JWT claim) since
// rotation has no prior access token to copy from.
type RotationResult struct {
	RawToken string
	UserID   uuid.UUID
	Email    string
	Role     string
}

// hashToken returns the deterministic, indexable digest of a raw refresh
// token for storage/lookup. SHA-256 rather than bcrypt is deliberate: the raw
// token is already a 256-bit random secret, so it needs no salted slow hash,
// and a fast deterministic digest is what allows an indexed equality lookup
// (WHERE token_hash = $1) instead of an O(n) per-row bcrypt compare.
func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// generateToken returns a new opaque, high-entropy refresh token. The raw
// value is handed to the caller exactly once and is never itself stored.
func generateToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// Create mints a brand-new refresh token, starting a fresh rotation family,
// for userID. Used only at login.
func (r *RefreshTokenRepo) Create(ctx context.Context, userID uuid.UUID, ttl time.Duration) (string, error) {
	ctx, span := refreshTokenTracer.Start(ctx, "RefreshTokenRepo.Create",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	raw, err := generateToken()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", err
	}

	_, err = r.db.ExecContext(ctx, `
		INSERT INTO refresh_tokens (id, user_id, token_hash, family_id, expires_at)
		VALUES ($1, $2, $3, $4, now() + ($5 * interval '1 second'))
	`, uuid.New(), userID, hashToken(raw), uuid.New(), int64(ttl.Seconds()))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", err
	}
	return raw, nil
}

// RotateToken atomically consumes rawToken and, if it is still valid and its
// owner is active, issues a new token in the same rotation family together
// with the fresh access-token claims (email/role). On rejection it returns
// ErrUserBanned (owner no longer active), ErrRefreshTokenReused (the token
// was already rotated once before -- a signal of possible theft, and every
// active token for the user is revoked as a side effect), or
// ErrRefreshTokenInvalid (not found, already revoked, or expired).
func (r *RefreshTokenRepo) RotateToken(ctx context.Context, rawToken string, newTTL time.Duration) (RotationResult, error) {
	ctx, span := refreshTokenTracer.Start(ctx, "RefreshTokenRepo.RotateToken",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	hash := hashToken(rawToken)

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return RotationResult{}, err
	}
	defer tx.Rollback()

	// Self-contained conditional UPDATE: the only statement here that does
	// concurrency control, and its WHERE clause references only this row's
	// own columns. See docs/decisions.md Decision 27 -- a cross-table
	// reference inside a conditional UPDATE's WHERE is not safely re-checked
	// by EvalPlanQual under lock contention, so any cross-table check (the
	// user's status/role) is deliberately done as a separate plain SELECT
	// below instead of folded into this UPDATE. RowsAffected()==0 is a normal
	// rejection, not a system error -- the same idiom as the ticket_stock
	// availability check.
	var oldID, familyID, userID uuid.UUID
	err = tx.QueryRowContext(ctx, `
		UPDATE refresh_tokens
		SET used_at = now()
		WHERE token_hash = $1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()
		RETURNING id, user_id, family_id
	`, hash).Scan(&oldID, &userID, &familyID)

	if err != nil {
		if err != sql.ErrNoRows {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return RotationResult{}, err
		}
		return classifyRotationFailure(ctx, tx, span, hash)
	}

	// Plain read, no UPDATE, no EvalPlanQual concern. Serves two purposes at
	// once: the ban/demotion re-check gate, and supplying the *current*
	// email/role for the new access token (rotation has no prior JWT to copy
	// from -- it must look this up fresh regardless).
	var status, email, role string
	err = tx.QueryRowContext(ctx, `SELECT status, email, role FROM users WHERE id = $1`, userID).Scan(&status, &email, &role)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return RotationResult{}, err
	}
	if status != "active" {
		span.SetAttributes(attribute.String("refresh.result", "banned"))
		// Commit (don't let the deferred Rollback undo Statement 1): the
		// used_at mark from Statement 1 must persist so this token is dead on
		// arrival, closing the narrow race window where a token issued or
		// rotated concurrently with a ban's revoke-all sweep could otherwise
		// escape it and remain presentable indefinitely.
		if cerr := tx.Commit(); cerr != nil {
			span.RecordError(cerr)
			span.SetStatus(codes.Error, cerr.Error())
			return RotationResult{}, cerr
		}
		return RotationResult{}, appErr.ErrUserBanned
	}

	newRaw, err := generateToken()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return RotationResult{}, err
	}
	newID := uuid.New()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO refresh_tokens (id, user_id, token_hash, family_id, rotated_from, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + ($6 * interval '1 second'))
	`, newID, userID, hashToken(newRaw), familyID, oldID, int64(newTTL.Seconds()))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return RotationResult{}, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return RotationResult{}, err
	}

	span.SetAttributes(attribute.String("refresh.result", "rotated"))
	return RotationResult{RawToken: newRaw, UserID: userID, Email: email, Role: role}, nil
}

// classifyRotationFailure runs inside RotateToken's transaction after the
// conditional UPDATE affected 0 rows. It distinguishes not-found / expired /
// already-revoked from reuse (a previously-rotated token presented again)
// purely for internal metrics/logging -- the HTTP layer maps every branch to
// the same external 401 so a client can never distinguish which case
// occurred. On reuse, every active token for the user is revoked before
// returning, since the account may be compromised.
func classifyRotationFailure(ctx context.Context, tx *sql.Tx, span trace.Span, hash string) (RotationResult, error) {
	var userID uuid.UUID
	var usedAt, revokedAt sql.NullTime
	var expiresAt time.Time
	err := tx.QueryRowContext(ctx, `
		SELECT user_id, used_at, revoked_at, expires_at
		FROM refresh_tokens WHERE token_hash = $1
	`, hash).Scan(&userID, &usedAt, &revokedAt, &expiresAt)
	if err != nil {
		if err == sql.ErrNoRows {
			span.SetAttributes(attribute.String("refresh.result", "not_found"))
			if cerr := tx.Commit(); cerr != nil {
				return RotationResult{}, cerr
			}
			return RotationResult{}, appErr.ErrRefreshTokenInvalid
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return RotationResult{}, err
	}

	if usedAt.Valid {
		span.SetAttributes(attribute.String("refresh.result", "reuse_detected"))
		if err := revokeRefreshTokensTx(ctx, tx, userID, "reuse_detected"); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return RotationResult{}, err
		}
		if err := tx.Commit(); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return RotationResult{}, err
		}
		return RotationResult{}, appErr.ErrRefreshTokenReused
	}

	result := "expired"
	if revokedAt.Valid {
		result = "revoked"
	}
	span.SetAttributes(attribute.String("refresh.result", result))
	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return RotationResult{}, err
	}
	return RotationResult{}, appErr.ErrRefreshTokenInvalid
}

// revokeRefreshTokensTx revokes every active (not yet used, not yet revoked)
// refresh token belonging to userID, inside the caller's transaction. Called
// both from this file's own reuse-detection branch and, cross-file, from
// user_repo.go's ban/demote paths -- the same "free function taking *sql.Tx"
// idiom as confirmTicketStock/releaseConfirmedTicketStock in
// reservation_repo.go being called from payment_repo.go. 0 rows affected (no
// active tokens for the user) is a normal outcome, not an error.
func revokeRefreshTokensTx(ctx context.Context, tx *sql.Tx, userID uuid.UUID, reason string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = now(), revoked_reason = $2
		WHERE user_id = $1 AND revoked_at IS NULL AND used_at IS NULL
	`, userID, reason)
	return err
}

// RevokeAllForUser revokes every active refresh token belonging to userID in
// its own, standalone transaction. Callers that already have an open
// transaction spanning another change to the same user (e.g. ban/demote,
// which must be atomic with their users-table UPDATE) should call
// revokeRefreshTokensTx directly inside that transaction instead.
func (r *RefreshTokenRepo) RevokeAllForUser(ctx context.Context, userID uuid.UUID, reason string) error {
	ctx, span := refreshTokenTracer.Start(ctx, "RefreshTokenRepo.RevokeAllForUser",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	defer tx.Rollback()

	if err := revokeRefreshTokensTx(ctx, tx, userID, reason); err != nil {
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

// RevokeOne revokes exactly the presented token (self-service logout).
// Revoking an already-dead or nonexistent token is deliberately a no-op, not
// an error -- the caller always responds uniformly regardless, to avoid
// leaking token validity.
func (r *RefreshTokenRepo) RevokeOne(ctx context.Context, rawToken string) error {
	ctx, span := refreshTokenTracer.Start(ctx, "RefreshTokenRepo.RevokeOne",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	_, err := r.db.ExecContext(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = now(), revoked_reason = 'logout'
		WHERE token_hash = $1 AND revoked_at IS NULL AND used_at IS NULL
	`, hashToken(rawToken))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

// DeleteExpiredBefore permanently removes refresh_tokens rows whose
// expires_at is older than cutoff -- both never-used rows that simply lapsed
// and rows long past their rotation/revocation, kept only for the retention
// window's audit value up to that point. Used by the periodic cleanup
// sweep.
func (r *RefreshTokenRepo) DeleteExpiredBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	ctx, span := refreshTokenTracer.Start(ctx, "RefreshTokenRepo.DeleteExpiredBefore",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	res, err := r.db.ExecContext(ctx, `DELETE FROM refresh_tokens WHERE expires_at < $1`, cutoff)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
