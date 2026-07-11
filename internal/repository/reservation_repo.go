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

var repoTracer = tracing.Tracer("ticket-system/repository")

type Reservation struct {
	ID         uuid.UUID
	ActivityID int64
	UserID     uuid.UUID
	Status     string
	ExpiresAt  time.Time
	CreatedAt  time.Time
}

type ReservationRepo struct {
	db *sql.DB
}

func NewReservationRepo(db *sql.DB) *ReservationRepo {
	return &ReservationRepo{db: db}
}

type activityExpireCount struct {
	ActivityID int64
	Cnt        int64
}

func (r *ReservationRepo) CreateReservation(ctx context.Context, activityID int64, userID uuid.UUID, ttl time.Duration) (uuid.UUID, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.CreateReservation",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("activity.id", activityID),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	id := uuid.New()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback()

	// Ban check: re-verify user status inside the tx to close the TOCTOU window
	// between RequireActive middleware and the actual DB write.
	var userStatus string
	err = tx.QueryRowContext(ctx,
		`SELECT status FROM users WHERE id = $1`,
		userID,
	).Scan(&userStatus)
	if err != nil {
		if err == sql.ErrNoRows {
			return uuid.Nil, appErr.ErrForbidden
		}
		return uuid.Nil, err
	}
	if userStatus != "active" {
		return uuid.Nil, appErr.ErrUserBanned
	}

	// 檢查 user 是否已對此 activity 有 confirmed 或 active(未過期) 的預約
	var alreadyPurchased bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM reservations
			WHERE user_id = $1 AND activity_id = $2
			  AND (status = 'confirmed' OR (status = 'active' AND expires_at > now()))
		)
	`, userID, activityID).Scan(&alreadyPurchased)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return uuid.Nil, err
	}
	if alreadyPurchased {
		span.RecordError(appErr.ErrAlreadyPurchased)
		span.SetStatus(codes.Error, appErr.ErrAlreadyPurchased.Error())
		return uuid.Nil, appErr.ErrAlreadyPurchased
	}

	// 檢查 availability：counter-based guard (Decision 27). A cross-table
	// COUNT(*) subquery here would be re-evaluated by PostgreSQL's
	// EvalPlanQual against a stale snapshot when this UPDATE has to wait on
	// a concurrent writer's row lock — confirmed by a deterministic
	// pg_sleep repro (TestCreateReservation_ConcurrentBlockedUpdate_NoStaleAvailabilityCheck).
	// Referencing only this row's own columns keeps the re-check correct,
	// since EvalPlanQual always re-fetches the current row itself.
	var newActive int
	err = tx.QueryRowContext(ctx, `
		UPDATE ticket_stock
		SET active_reservations = active_reservations + 1
		WHERE activity_id = $1
		  AND (total_quantity - confirmed_quantity - active_reservations) > 0
		RETURNING active_reservations
	`, activityID).Scan(&newActive)

	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrSoldOut)
			span.SetStatus(codes.Error, appErr.ErrSoldOut.Error())
			return uuid.Nil, appErr.ErrSoldOut
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return uuid.Nil, err
	}

	//建立 reservation
	_, err = tx.ExecContext(ctx, `
		INSERT INTO reservations (id, activity_id, user_id, status, expires_at)
		VALUES ($1, $2, $3, 'active', now() + ($4 * interval '1 second'))
	`, id, activityID, userID, int64(ttl.Seconds()))

	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return uuid.Nil, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return uuid.Nil, err
	}

	span.SetAttributes(attribute.String("reservation.id", id.String()))
	return id, nil
}

// confirmTicketStock moves one unit of stock from active_reservations to
// confirmed_quantity for activityID, inside the caller's transaction. Shared
// by ConfirmReservation and PaymentRepo.RecordWebhookEvent's succeeded path.
func confirmTicketStock(ctx context.Context, tx *sql.Tx, activityID int64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE ticket_stock
		SET confirmed_quantity  = confirmed_quantity + 1,
		    active_reservations = active_reservations - 1
		WHERE activity_id = $1
		  AND confirmed_quantity  < total_quantity
		  AND active_reservations > 0
	`, activityID)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return appErr.ErrActiveReservationsDrift
	}
	return nil
}

// releaseConfirmedTicketStock reverses one unit of confirmed_quantity for
// activityID, inside the caller's transaction. Mirror image of
// confirmTicketStock, used by PaymentRepo.RecordWebhookEvent's refunded
// path. Only confirmed_quantity moves — a refund cancels the reservation, it
// does not resurrect active_reservations.
func releaseConfirmedTicketStock(ctx context.Context, tx *sql.Tx, activityID int64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE ticket_stock
		SET confirmed_quantity = confirmed_quantity - 1
		WHERE activity_id = $1
		  AND confirmed_quantity > 0
	`, activityID)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return appErr.ErrConfirmedQuantityDrift
	}
	return nil
}

func (r *ReservationRepo) ConfirmReservation(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) error {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.ConfirmReservation",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Ban check: re-verify user status inside the tx to close the TOCTOU window
	// between RequireActive middleware and the actual DB write.
	var userStatus string
	err = tx.QueryRowContext(ctx,
		`SELECT status FROM users WHERE id = $1`,
		userID,
	).Scan(&userStatus)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrForbidden)
			span.SetStatus(codes.Error, appErr.ErrForbidden.Error())
			return appErr.ErrForbidden
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	if userStatus != "active" {
		span.RecordError(appErr.ErrUserBanned)
		span.SetStatus(codes.Error, appErr.ErrUserBanned.Error())
		return appErr.ErrUserBanned
	}

	//reservation：active -> confirmed (must belong to user)
	var activityID int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'confirmed'
		WHERE id = $1
		  AND user_id = $2
		  AND status = 'active'
		  AND expires_at > now()
		RETURNING activity_id
	`, reservationID, userID).Scan(&activityID)

	if err != nil {
		if err == sql.ErrNoRows {
			if _, diagErr := diagnoseReservationForCaller(ctx, tx, span, reservationID, userID); diagErr != nil {
				return diagErr
			}
			// Reservation belongs to user but is no longer active (expired or already confirmed).
			span.RecordError(appErr.ErrReservationExpired)
			span.SetStatus(codes.Error, appErr.ErrReservationExpired.Error())
			return appErr.ErrReservationExpired
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	// ticket_stock：confirmed +1 / active -1
	if err := confirmTicketStock(ctx, tx, activityID); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	// create order — amount_cents/currency snapshot the activity's price at
	// confirm time (no separate checkout step exists yet); a.id = $2 is
	// FK-guaranteed to match exactly one row, so this never inserts 0 rows.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO orders (reservation_id, activity_id, user_id, status, amount_cents, currency)
		SELECT $1, a.id, $3, 'created', a.price_cents, a.currency
		FROM activities a
		WHERE a.id = $2
		ON CONFLICT (reservation_id) DO NOTHING
	`, reservationID, activityID, userID)

	if err != nil {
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

// excludeActivityIDs quarantines activities whose counters ReconcileCounters
// could not repair (CHECK-violating reality): their rows must not be expired
// while the decrement below is guaranteed to fail, or the whole batch —
// oldest-first, so a poisoned row is always picked — rolls back every tick
// and no reservation anywhere ever expires (observed live; see
// docs/runbook.md section 17). Empty/nil means no exclusion.
func (r *ReservationRepo) ExpireReservationsBatch(ctx context.Context, limit int, excludeActivityIDs []int64) (int64, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.ExpireReservationsBatch",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int("batch.limit", limit),
			attribute.Int("batch.excluded_activities", len(excludeActivityIDs)),
		),
	)
	defer span.End()

	if limit <= 0 {
		return 0, nil
	}

	// pq.Array(nil) binds SQL NULL, and `NOT (x = ANY(NULL))` is NULL —
	// which WHERE treats as false, silently picking zero rows. An empty
	// non-nil slice binds '{}', which behaves as "exclude nothing".
	if excludeActivityIDs == nil {
		excludeActivityIDs = []int64{}
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	//Pick expired active rows (lock them), update them to expired, cascade the
	//expiry to any pending_payment order riding on them (payment-timeout
	//release, see docs/decisions.md Decision 24), and return grouped counts
	//per activity. orders_expired is intentionally unreferenced by the final
	//SELECT — Postgres still executes a data-modifying CTE to completion for
	//its side effect even when nothing reads its output.
	rows, err := tx.QueryContext(ctx, `
		WITH picked AS (
			SELECT id, activity_id
			FROM reservations
			WHERE status = 'active'
			  AND expires_at <= now()
			  AND NOT (activity_id = ANY($2))
			ORDER BY expires_at
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		),
		updated AS (
			UPDATE reservations r
			SET status = 'expired'
			FROM picked p
			WHERE r.id = p.id
			RETURNING p.activity_id, r.id AS reservation_id
		),
		orders_expired AS (
			UPDATE orders o
			SET status = 'expired'
			FROM updated u
			WHERE o.reservation_id = u.reservation_id
			  AND o.status = 'pending_payment'
			RETURNING o.id
		)
		SELECT activity_id, COUNT(*) AS cnt
		FROM updated
		GROUP BY activity_id
	`, limit, pq.Array(excludeActivityIDs))
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var groups []activityExpireCount
	var expiredTotal int64

	for rows.Next() {
		var g activityExpireCount
		if err := rows.Scan(&g.ActivityID, &g.Cnt); err != nil {
			return 0, err
		}
		groups = append(groups, g)
		expiredTotal += g.Cnt
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	// Nothing picked
	if expiredTotal == 0 {
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return 0, nil
	}

	//Decrement active_reservations per activity (still in same tx)
	for _, g := range groups {
		res, err := tx.ExecContext(ctx, `
			UPDATE ticket_stock
			SET active_reservations = active_reservations - $2
			WHERE activity_id = $1
			  AND active_reservations >= $2
		`, g.ActivityID, g.Cnt)
		if err != nil {
			return 0, err
		}

		affected, _ := res.RowsAffected()
		if affected == 0 {
			//counter drift or manual data corruption.
			return 0, appErr.ErrActiveReservationsDrift
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return expiredTotal, nil
}

func (r *ReservationRepo) GetReservationByID(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) (*Reservation, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.GetReservationByID",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	var res Reservation
	err := r.db.QueryRowContext(ctx, `
		SELECT id, activity_id, user_id, status, expires_at, created_at
		FROM reservations
		WHERE id = $1
	`, reservationID).Scan(&res.ID, &res.ActivityID, &res.UserID, &res.Status, &res.ExpiresAt, &res.CreatedAt)

	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrReservationNotFound)
			span.SetStatus(codes.Error, appErr.ErrReservationNotFound.Error())
			return nil, appErr.ErrReservationNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if res.UserID != userID {
		span.RecordError(appErr.ErrForbidden)
		span.SetStatus(codes.Error, appErr.ErrForbidden.Error())
		return nil, appErr.ErrForbidden
	}

	return &res, nil
}

func (r *ReservationRepo) CancelReservation(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID) error {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.CancelReservation",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Atomically transition active → cancelled for the owning user.
	var activityID int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'cancelled'
		WHERE id = $1
		  AND user_id = $2
		  AND status = 'active'
		RETURNING activity_id
	`, reservationID, userID).Scan(&activityID)

	if err != nil {
		if err == sql.ErrNoRows {
			status, diagErr := diagnoseReservationForCaller(ctx, tx, span, reservationID, userID)
			if diagErr != nil {
				return diagErr
			}
			switch status {
			case "confirmed":
				span.RecordError(appErr.ErrReservationAlreadyConfirmed)
				span.SetStatus(codes.Error, appErr.ErrReservationAlreadyConfirmed.Error())
				return appErr.ErrReservationAlreadyConfirmed
			case "cancelled":
				span.RecordError(appErr.ErrReservationCancelled)
				span.SetStatus(codes.Error, appErr.ErrReservationCancelled.Error())
				return appErr.ErrReservationCancelled
			default: // expired
				span.RecordError(appErr.ErrReservationExpired)
				span.SetStatus(codes.Error, appErr.ErrReservationExpired.Error())
				return appErr.ErrReservationExpired
			}
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	// Decrement active_reservations for the activity.
	res, err := tx.ExecContext(ctx, `
		UPDATE ticket_stock
		SET active_reservations = active_reservations - 1
		WHERE activity_id = $1
		  AND active_reservations > 0
	`, activityID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		span.RecordError(appErr.ErrActiveReservationsDrift)
		span.SetStatus(codes.Error, appErr.ErrActiveReservationsDrift.Error())
		return appErr.ErrActiveReservationsDrift
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	return nil
}

// CheckoutResult is the pending_payment order snapshot returned by Checkout —
// possibly pre-existing, on an idempotent repeat call for the same reservation.
type CheckoutResult struct {
	OrderID     int64
	AmountCents int64
	Currency    string
	Status      string
}

// Checkout extends the reservation's expiry into a payment window (reusing
// the existing expiry/cleanup machinery — no new reclaim path needed) and
// atomically creates (or, on a repeat call, fetches) a pending_payment order
// snapshotting the activity's current price. It does not transition
// reservations.status: the reservation stays 'active' throughout the payment
// window, exactly like before checkout existed.
func (r *ReservationRepo) Checkout(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID, paymentTTL time.Duration, idempotencyKey *uuid.UUID) (CheckoutResult, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.Checkout",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.String("reservation.id", reservationID.String()),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return CheckoutResult{}, err
	}
	defer tx.Rollback()

	// Ban check: re-verify user status inside the tx to close the TOCTOU window
	// between RequireActive middleware and the actual DB write.
	var userStatus string
	err = tx.QueryRowContext(ctx,
		`SELECT status FROM users WHERE id = $1`,
		userID,
	).Scan(&userStatus)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrForbidden)
			span.SetStatus(codes.Error, appErr.ErrForbidden.Error())
			return CheckoutResult{}, appErr.ErrForbidden
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return CheckoutResult{}, err
	}
	if userStatus != "active" {
		span.RecordError(appErr.ErrUserBanned)
		span.SetStatus(codes.Error, appErr.ErrUserBanned.Error())
		return CheckoutResult{}, appErr.ErrUserBanned
	}

	// Extend into a payment window; also serves as the "is this reservation
	// active and mine" guard. The expires_at > now() condition is required:
	// without it, a client could hammer checkout to resurrect a reservation
	// whose TTL already lapsed but hasn't yet been swept by the cleanup
	// worker, defeating expiry entirely.
	var activityID int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET expires_at = now() + ($3 * interval '1 second')
		WHERE id = $1
		  AND user_id = $2
		  AND status = 'active'
		  AND expires_at > now()
		RETURNING activity_id
	`, reservationID, userID, int64(paymentTTL.Seconds())).Scan(&activityID)

	if err != nil {
		if err == sql.ErrNoRows {
			status, diagErr := diagnoseReservationForCaller(ctx, tx, span, reservationID, userID)
			if diagErr != nil {
				return CheckoutResult{}, diagErr
			}
			switch status {
			case "confirmed":
				span.RecordError(appErr.ErrReservationAlreadyConfirmed)
				span.SetStatus(codes.Error, appErr.ErrReservationAlreadyConfirmed.Error())
				return CheckoutResult{}, appErr.ErrReservationAlreadyConfirmed
			case "cancelled":
				span.RecordError(appErr.ErrReservationCancelled)
				span.SetStatus(codes.Error, appErr.ErrReservationCancelled.Error())
				return CheckoutResult{}, appErr.ErrReservationCancelled
			default: // expired, or active with a lapsed expires_at not yet reaped
				span.RecordError(appErr.ErrReservationExpired)
				span.SetStatus(codes.Error, appErr.ErrReservationExpired.Error())
				return CheckoutResult{}, appErr.ErrReservationExpired
			}
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return CheckoutResult{}, err
	}

	// Idempotent upsert: first call inserts the pending_payment snapshot; a
	// repeat call hits the reservation_id unique constraint, and the no-op
	// DO UPDATE SET status=orders.status makes RETURNING fire on the conflict
	// path too (a plain DO NOTHING returns 0 rows there). amount_cents/currency
	// are never touched by this no-op update, so the first call's snapshot
	// survives untouched on every repeat.
	// idempotency_key is only ever written by this INSERT's SELECT branch; the
	// ON CONFLICT DO UPDATE below never touches it, and Postgres's speculative
	// insertion aborts on the reservation_id arbiter conflict before checking
	// any other unique constraint — so a repeat call's idempotencyKey argument
	// is never even validated against other rows, and the first call's key
	// survives every replay untouched.
	var result CheckoutResult
	err = tx.QueryRowContext(ctx, `
		INSERT INTO orders (reservation_id, activity_id, user_id, status, amount_cents, currency, idempotency_key)
		SELECT $1, a.id, $3, 'pending_payment', a.price_cents, a.currency, $4
		FROM activities a
		WHERE a.id = $2
		ON CONFLICT (reservation_id) DO UPDATE SET status = orders.status
		RETURNING id, amount_cents, currency, status
	`, reservationID, activityID, userID, idempotencyKey).Scan(&result.OrderID, &result.AmountCents, &result.Currency, &result.Status)
	if err != nil {
		if pqErr, ok := err.(*pq.Error); ok && pqErr.Code == "23505" {
			// reservation_id's own conflict is absorbed by ON CONFLICT above,
			// so a unique_violation surfacing here can only be idempotency_key:
			// a different reservation's checkout reused this client-supplied key.
			span.RecordError(appErr.ErrIdempotencyKeyConflict)
			span.SetStatus(codes.Error, appErr.ErrIdempotencyKeyConflict.Error())
			return CheckoutResult{}, appErr.ErrIdempotencyKeyConflict
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return CheckoutResult{}, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return CheckoutResult{}, err
	}
	return result, nil
}

// diagnoseReservationForCaller is called after an UPDATE ... RETURNING on reservations returns no rows.
// It runs a separate SELECT to classify the failure into one of three categories:
//   - ErrReservationNotFound  — the row does not exist
//   - ErrForbidden            — the row exists but belongs to a different user
//   - (status, nil)           — the row belongs to callerID; caller decides the terminal error from status
//
// Note: this SELECT is not atomic with the preceding UPDATE. The status returned reflects the
// reservation state at query time, which may differ from the state that caused the UPDATE to miss
// (e.g. a concurrent expiry between the two statements). Use only for error classification.
func diagnoseReservationForCaller(
	ctx context.Context, tx *sql.Tx, span trace.Span,
	resID, callerID uuid.UUID,
) (string, error) {
	var ownerID uuid.UUID
	var status string
	diagErr := tx.QueryRowContext(ctx,
		`SELECT user_id, status FROM reservations WHERE id = $1`, resID,
	).Scan(&ownerID, &status)

	if diagErr == sql.ErrNoRows {
		span.RecordError(appErr.ErrReservationNotFound)
		span.SetStatus(codes.Error, appErr.ErrReservationNotFound.Error())
		return "", appErr.ErrReservationNotFound
	}
	if diagErr != nil {
		span.RecordError(diagErr)
		span.SetStatus(codes.Error, diagErr.Error())
		return "", appErr.ErrInternalError
	}
	if ownerID != callerID {
		span.RecordError(appErr.ErrForbidden)
		span.SetStatus(codes.Error, appErr.ErrForbidden.Error())
		return "", appErr.ErrForbidden
	}
	return status, nil
}

// ReconcileCounters corrects active_reservations for any activity where the
// counter has drifted from the actual count of active reservations. Each
// activity is corrected by its own statement: a single all-activities UPDATE
// is atomic, so one activity whose recomputed count violates
// chk_ts_active_plus_confirmed_le_total (reality itself breaks the invariant —
// possible only for rows injected outside the app) would roll back every
// other activity's correction too, wedging reconciliation system-wide until
// manual cleanup (observed live; see docs/runbook.md section 17).
// Returns the number of activities corrected and the IDs of activities whose
// correction the CHECK constraint rejected — those need manual investigation,
// not retries.
func (r *ReservationRepo) ReconcileCounters(ctx context.Context) (int64, []int64, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.ReconcileCounters",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	rows, err := r.db.QueryContext(ctx, `
		SELECT ts.activity_id
		FROM ticket_stock ts
		LEFT JOIN reservations r ON r.activity_id = ts.activity_id AND r.status = 'active'
		GROUP BY ts.activity_id, ts.active_reservations
		HAVING ts.active_reservations != COUNT(r.id)
		ORDER BY ts.activity_id
	`)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return 0, nil, err
	}
	defer rows.Close()

	var drifted []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return 0, nil, err
		}
		drifted = append(drifted, id)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return 0, nil, err
	}

	var fixed int64
	var failed []int64
	for _, id := range drifted {
		// The count is re-derived inside the UPDATE (not reused from the
		// SELECT above) and the != guard is kept, so an activity that
		// converged in between is a harmless no-op.
		res, err := r.db.ExecContext(ctx, `
			UPDATE ticket_stock ts
			SET active_reservations = sub.actual_count
			FROM (
				SELECT COUNT(*) AS actual_count
				FROM reservations
				WHERE activity_id = $1 AND status = 'active'
			) sub
			WHERE ts.activity_id = $1
			  AND ts.active_reservations != sub.actual_count
		`, id)
		if err != nil {
			if pqErr, ok := err.(*pq.Error); ok && pqErr.Code == "23514" { // check_violation
				failed = append(failed, id)
				continue
			}
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return fixed, failed, err
		}
		if n, err := res.RowsAffected(); err == nil {
			fixed += n
		}
	}

	span.SetAttributes(
		attribute.Int64("reconcile.fixed", fixed),
		attribute.Int("reconcile.failed", len(failed)),
	)
	return fixed, failed, nil
}
