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
	TierID     int64
	UserID     uuid.UUID
	Status     string
	ExpiresAt  time.Time
	CreatedAt  time.Time
	Quantity   int64
}

type ReservationRepo struct {
	db *sql.DB
}

func NewReservationRepo(db *sql.DB) *ReservationRepo {
	return &ReservationRepo{db: db}
}

// expiredReservation is one row expired by ExpireReservationsBatch. The
// batch needs two different aggregations of the same expired set (per
// tier for the stock release, per user+activity for the purchase-limit
// release), which a single SQL GROUP BY can't produce at once — so the
// raw per-row set is aggregated in Go instead.
type expiredReservation struct {
	ActivityID int64
	TierID     int64
	UserID     uuid.UUID
	Quantity   int64
}

func (r *ReservationRepo) CreateReservation(ctx context.Context, activityID int64, tierID int64, userID uuid.UUID, ttl time.Duration, quantity int64) (uuid.UUID, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.CreateReservation",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("activity.id", activityID),
			attribute.Int64("tier.id", tierID),
			attribute.String("user.id", userID.String()),
			attribute.Int64("reservation.quantity", quantity),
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

	// 檢查 user 是否已對此票種有 confirmed 或 active(未過期) 的預約。依使用者
	// 決策，唯一性放寬到「每人每票種一筆」而非「每人每活動一筆」，所以這裡
	// 保留 activity_id 條件的同時加上 tier_id——同一使用者可以對同活動的
	// 不同票種各自持有一筆已確認 reservation。
	var alreadyPurchased bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM reservations
			WHERE user_id = $1 AND activity_id = $2 AND tier_id = $3
			  AND (status = 'confirmed' OR (status = 'active' AND expires_at > now()))
		)
	`, userID, activityID, tierID).Scan(&alreadyPurchased)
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

	// 每人限購上限（跨票種加總，見 docs 設計說明）。activities.max_tickets_per_user
	// 是很少變動的管理端設定值，這裡的普通讀取不是併發熱點；真正的併發安全性
	// 完全靠下面對 user_activity_ticket_counts 的 atomic upsert，不是這個
	// SELECT 本身。sql.ErrNoRows（activityID 根本不存在）刻意不視為錯誤——當
	// 作沒有限制處理，讓後面既有的 ticket_stock guard 用既有邏輯正確地把
	// 不存在的活動/票種擋下來（維持原本的行為，不在這裡新增一條錯誤路徑）。
	var maxTicketsPerUser sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT max_tickets_per_user FROM activities WHERE id = $1`, activityID,
	).Scan(&maxTicketsPerUser)
	if err != nil && err != sql.ErrNoRows {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return uuid.Nil, err
	}
	if maxTicketsPerUser.Valid {
		if quantity > maxTicketsPerUser.Int64 {
			span.RecordError(appErr.ErrPurchaseLimitExceeded)
			span.SetStatus(codes.Error, appErr.ErrPurchaseLimitExceeded.Error())
			return uuid.Nil, appErr.ErrPurchaseLimitExceeded
		}
		// atomic conditional upsert — same "check + increment in one
		// statement" idiom ticket_stock itself uses. The WHERE guard only
		// protects the ON CONFLICT (update) branch; a brand-new row's
		// INSERT branch has no existing value to compare against, which is
		// exactly why the quantity>max check above must happen first.
		var newReserved int64
		err = tx.QueryRowContext(ctx, `
			INSERT INTO user_activity_ticket_counts (user_id, activity_id, reserved_quantity)
			VALUES ($1, $2, $3)
			ON CONFLICT (user_id, activity_id) DO UPDATE
			SET reserved_quantity = user_activity_ticket_counts.reserved_quantity + $3
			WHERE user_activity_ticket_counts.reserved_quantity + $3 <= $4
			RETURNING reserved_quantity
		`, userID, activityID, quantity, maxTicketsPerUser.Int64).Scan(&newReserved)
		if err != nil {
			if err == sql.ErrNoRows {
				span.RecordError(appErr.ErrPurchaseLimitExceeded)
				span.SetStatus(codes.Error, appErr.ErrPurchaseLimitExceeded.Error())
				return uuid.Nil, appErr.ErrPurchaseLimitExceeded
			}
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return uuid.Nil, err
		}
	}

	// 檢查 availability：counter-based guard (Decision 27). A cross-table
	// COUNT(*) subquery here would be re-evaluated by PostgreSQL's
	// EvalPlanQual against a stale snapshot when this UPDATE has to wait on
	// a concurrent writer's row lock — confirmed by a deterministic
	// pg_sleep repro (TestCreateReservation_ConcurrentBlockedUpdate_NoStaleAvailabilityCheck).
	// Referencing only this row's own columns keeps the re-check correct,
	// since EvalPlanQual always re-fetches the current row itself — adding
	// tier_id to the WHERE clause doesn't change this, it's still the same
	// row's own column, not a cross-table read.
	var newActive int
	err = tx.QueryRowContext(ctx, `
		UPDATE ticket_stock
		SET active_reservations = active_reservations + $3
		WHERE activity_id = $1 AND tier_id = $2
		  AND (total_quantity - confirmed_quantity - active_reservations) >= $3
		RETURNING active_reservations
	`, activityID, tierID, quantity).Scan(&newActive)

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
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at, quantity)
		VALUES ($1, $2, $3, $4, 'active', now() + ($5 * interval '1 second'), $6)
	`, id, activityID, tierID, userID, int64(ttl.Seconds()), quantity)

	if err != nil {
		// idx_reservations_user_tier_active is what actually enforces "one
		// active reservation per user per tier". The EXISTS guard above is
		// check-then-act and concurrent callers all clear it, so this is the
		// real gate and losing it is an ordinary business rejection, not a
		// system error — same outcome the guard produces, so the caller sees
		// one consistent error either way. Matched by constraint name so an
		// unrelated unique violation still surfaces as an error.
		// The whole transaction rolls back with it, which is what returns this
		// caller's already-applied ticket_stock increment.
		if pqErr, ok := err.(*pq.Error); ok &&
			pqErr.Code == "23505" && pqErr.Constraint == "idx_reservations_user_tier_active" {
			span.RecordError(appErr.ErrAlreadyPurchased)
			span.SetStatus(codes.Error, appErr.ErrAlreadyPurchased.Error())
			return uuid.Nil, appErr.ErrAlreadyPurchased
		}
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

// confirmTicketStock moves quantity units of stock from active_reservations
// to confirmed_quantity for the (activityID, tierID) row, inside the
// caller's transaction. Shared by ConfirmReservation and
// PaymentRepo.RecordWebhookEvent's succeeded path.
func confirmTicketStock(ctx context.Context, tx *sql.Tx, activityID, tierID int64, quantity int64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE ticket_stock
		SET confirmed_quantity  = confirmed_quantity + $3,
		    active_reservations = active_reservations - $3
		WHERE activity_id = $1 AND tier_id = $2
		  AND confirmed_quantity + $3 <= total_quantity
		  AND active_reservations >= $3
	`, activityID, tierID, quantity)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return appErr.ErrActiveReservationsDrift
	}
	return nil
}

// releaseConfirmedTicketStock reverses quantity units of confirmed_quantity
// for the (activityID, tierID) row, inside the caller's transaction. Mirror
// image of confirmTicketStock, used by PaymentRepo.RecordWebhookEvent's
// refunded path. Only confirmed_quantity moves — a refund cancels the
// reservation, it does not resurrect active_reservations.
func releaseConfirmedTicketStock(ctx context.Context, tx *sql.Tx, activityID, tierID int64, quantity int64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE ticket_stock
		SET confirmed_quantity = confirmed_quantity - $3
		WHERE activity_id = $1 AND tier_id = $2
		  AND confirmed_quantity >= $3
	`, activityID, tierID, quantity)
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
	var activityID, tierID, quantity int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'confirmed'
		WHERE id = $1
		  AND user_id = $2
		  AND status = 'active'
		  AND expires_at > now()
		RETURNING activity_id, tier_id, quantity
	`, reservationID, userID).Scan(&activityID, &tierID, &quantity)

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

	// ticket_stock：confirmed +quantity / active -quantity
	if err := confirmTicketStock(ctx, tx, activityID, tierID, quantity); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	// create order — amount_cents/currency snapshot the tier's price at
	// confirm time (no separate checkout step exists yet); tt.id = $3 is
	// FK-guaranteed to match exactly one row, so this never inserts 0 rows.
	// amount_cents is the tier's unit price times the reservation's quantity.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO orders (reservation_id, activity_id, tier_id, user_id, status, amount_cents, currency, quantity)
		SELECT $1, $2, $3, $4, 'created', tt.price_cents * $5, tt.currency, $5
		FROM ticket_tiers tt
		WHERE tt.id = $3
		ON CONFLICT (reservation_id) DO NOTHING
	`, reservationID, activityID, tierID, userID, quantity)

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

// excludeTierIDs quarantines tiers whose counters ReconcileCounters could
// not repair (CHECK-violating reality): their rows must not be expired
// while the decrement below is guaranteed to fail, or the whole batch —
// oldest-first, so a poisoned row is always picked — rolls back every tick
// and no reservation anywhere ever expires (observed live; see
// docs/runbook.md section 17). Quarantine is tier-scoped, not
// activity-scoped, so one poisoned tier no longer blocks a healthy sibling
// tier of the same activity. Empty/nil means no exclusion.
func (r *ReservationRepo) ExpireReservationsBatch(ctx context.Context, limit int, excludeTierIDs []int64) (int64, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.ExpireReservationsBatch",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int("batch.limit", limit),
			attribute.Int("batch.excluded_tiers", len(excludeTierIDs)),
		),
	)
	defer span.End()

	if limit <= 0 {
		return 0, nil
	}

	// pq.Array(nil) binds SQL NULL, and `NOT (x = ANY(NULL))` is NULL —
	// which WHERE treats as false, silently picking zero rows. An empty
	// non-nil slice binds '{}', which behaves as "exclude nothing".
	if excludeTierIDs == nil {
		excludeTierIDs = []int64{}
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	//Pick expired active rows (lock them), update them to expired, cascade the
	//expiry to any pending_payment order riding on them (payment-timeout
	//release, see docs/decisions.md Decision 24), and return the raw expired
	//set (ungrouped — grouped two different ways in Go below).
	//orders_expired is intentionally unreferenced by the final SELECT —
	//Postgres still executes a data-modifying CTE to completion for its
	//side effect even when nothing reads its output.
	rows, err := tx.QueryContext(ctx, `
		WITH picked AS (
			SELECT id, activity_id, tier_id, user_id, quantity
			FROM reservations
			WHERE status = 'active'
			  AND expires_at <= now()
			  AND NOT (tier_id = ANY($2))
			ORDER BY expires_at
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		),
		updated AS (
			UPDATE reservations r
			SET status = 'expired'
			FROM picked p
			WHERE r.id = p.id
			RETURNING p.activity_id, p.tier_id, p.user_id, p.quantity, r.id AS reservation_id
		),
		orders_expired AS (
			UPDATE orders o
			SET status = 'expired'
			FROM updated u
			WHERE o.reservation_id = u.reservation_id
			  AND o.status = 'pending_payment'
			RETURNING o.id
		)
		SELECT activity_id, tier_id, user_id, quantity
		FROM updated
	`, limit, pq.Array(excludeTierIDs))
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var expired []expiredReservation
	var expiredTotal int64

	for rows.Next() {
		var e expiredReservation
		if err := rows.Scan(&e.ActivityID, &e.TierID, &e.UserID, &e.Quantity); err != nil {
			return 0, err
		}
		expired = append(expired, e)
		expiredTotal += e.Quantity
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

	// Aggregate the same expired set two ways: per (activity, tier) for the
	// ticket_stock release, per (user, activity) for the purchase-limit
	// counter release. A single SQL GROUP BY can't serve both shapes at
	// once, so it's done here over the bounded (<= limit) result set.
	type tierKey struct {
		ActivityID int64
		TierID     int64
	}
	type userActivityKey struct {
		UserID     uuid.UUID
		ActivityID int64
	}
	tierTotals := make(map[tierKey]int64)
	userTotals := make(map[userActivityKey]int64)
	for _, e := range expired {
		tierTotals[tierKey{e.ActivityID, e.TierID}] += e.Quantity
		userTotals[userActivityKey{e.UserID, e.ActivityID}] += e.Quantity
	}

	//Decrement active_reservations per tier (still in same tx)
	for k, cnt := range tierTotals {
		res, err := tx.ExecContext(ctx, `
			UPDATE ticket_stock
			SET active_reservations = active_reservations - $3
			WHERE activity_id = $1 AND tier_id = $2
			  AND active_reservations >= $3
		`, k.ActivityID, k.TierID, cnt)
		if err != nil {
			return 0, err
		}

		affected, _ := res.RowsAffected()
		if affected == 0 {
			//counter drift or manual data corruption.
			return 0, appErr.ErrActiveReservationsDrift
		}
	}

	// Release the per-user purchase-limit counter (harmless no-op for
	// activities with no configured limit — see CreateReservation).
	for k, cnt := range userTotals {
		if _, err := tx.ExecContext(ctx, `
			UPDATE user_activity_ticket_counts
			SET reserved_quantity = reserved_quantity - $3
			WHERE user_id = $1 AND activity_id = $2 AND reserved_quantity >= $3
		`, k.UserID, k.ActivityID, cnt); err != nil {
			return 0, err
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
		SELECT id, activity_id, tier_id, user_id, status, expires_at, created_at, quantity
		FROM reservations
		WHERE id = $1
	`, reservationID).Scan(&res.ID, &res.ActivityID, &res.TierID, &res.UserID, &res.Status, &res.ExpiresAt, &res.CreatedAt, &res.Quantity)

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
	var activityID, tierID, quantity int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'cancelled'
		WHERE id = $1
		  AND user_id = $2
		  AND status = 'active'
		RETURNING activity_id, tier_id, quantity
	`, reservationID, userID).Scan(&activityID, &tierID, &quantity)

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

	// Decrement active_reservations for the tier.
	res, err := tx.ExecContext(ctx, `
		UPDATE ticket_stock
		SET active_reservations = active_reservations - $3
		WHERE activity_id = $1 AND tier_id = $2
		  AND active_reservations >= $3
	`, activityID, tierID, quantity)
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

	// Release the per-user purchase-limit counter (harmless no-op if this
	// activity has no configured limit — see CreateReservation; a
	// zero-row result here is the expected common case, not an error).
	if _, err := tx.ExecContext(ctx, `
		UPDATE user_activity_ticket_counts
		SET reserved_quantity = reserved_quantity - $3
		WHERE user_id = $1 AND activity_id = $2 AND reserved_quantity >= $3
	`, userID, activityID, quantity); err != nil {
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

// CheckoutResult is the pending_payment order snapshot returned by Checkout —
// possibly pre-existing, on an idempotent repeat call for the same reservation.
type CheckoutResult struct {
	OrderID     int64
	TierID      int64
	AmountCents int64
	Currency    string
	Status      string
	Quantity    int64
}

// Checkout extends the reservation's expiry into a payment window (reusing
// the existing expiry/cleanup machinery — no new reclaim path needed) and
// atomically creates (or, on a repeat call, fetches) a pending_payment order
// snapshotting the tier's current price. It does not transition
// reservations.status: the reservation stays 'active' throughout the payment
// window, exactly like before checkout existed.
//
// maxHold bounds how long one reservation may be held in total, counted from
// created_at, regardless of how many times checkout is called. Repeat calls
// still succeed and still return the same order — they just stop buying more
// time once the ceiling is reached.
func (r *ReservationRepo) Checkout(ctx context.Context, reservationID uuid.UUID, userID uuid.UUID, paymentTTL, maxHold time.Duration, idempotencyKey *uuid.UUID) (CheckoutResult, error) {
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
	//
	// maxHold caps the *total* lifetime of a reservation, measured from
	// created_at. Without it each call simply pushed expires_at another
	// paymentTTL into the future with no ceiling, so calling checkout on a
	// timer held the stock forever: RESERVATION_TTL never elapsed, the cleanup
	// worker never saw the row, and the tickets were never released. That needs
	// no exploit and no privilege — just an ordinary account calling a
	// documented endpoint on a loop — which is why it is treated as an
	// inventory-denial hole rather than a missing product feature.
	//
	// LEAST applies the ceiling; GREATEST makes the statement safe on its own
	// terms rather than relying on maxHold being configured larger than
	// RESERVATION_TTL: once the ceiling is reached (or already passed) the
	// window simply stops growing instead of being pulled backwards, so the
	// reservation still expires on its own schedule and no caller ever has time
	// taken away from them.
	var activityID, tierID, quantity int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET expires_at = GREATEST(
			expires_at,
			LEAST(now() + ($3 * interval '1 second'),
			      created_at + ($4 * interval '1 second'))
		)
		WHERE id = $1
		  AND user_id = $2
		  AND status = 'active'
		  AND expires_at > now()
		RETURNING activity_id, tier_id, quantity
	`, reservationID, userID, int64(paymentTTL.Seconds()), int64(maxHold.Seconds()),
	).Scan(&activityID, &tierID, &quantity)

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
		INSERT INTO orders (reservation_id, activity_id, tier_id, user_id, status, amount_cents, currency, idempotency_key, quantity)
		SELECT $1, $2, $3, $4, 'pending_payment', tt.price_cents * $6, tt.currency, $5, $6
		FROM ticket_tiers tt
		WHERE tt.id = $3
		ON CONFLICT (reservation_id) DO UPDATE SET status = orders.status
		RETURNING id, tier_id, amount_cents, currency, status, quantity
	`, reservationID, activityID, tierID, userID, idempotencyKey, quantity).Scan(&result.OrderID, &result.TierID, &result.AmountCents, &result.Currency, &result.Status, &result.Quantity)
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

// driftedTier is one (activity, tier) whose counter disagreed with reality,
// together with the two numbers that disagreement was derived from. Both are
// read by the same statement — and therefore the same snapshot — so they are
// a consistent pair; the repair below relies on that pairing.
type driftedTier struct {
	ActivityID int64
	TierID     int64
	Counter    int64 // ticket_stock.active_reservations as observed
	Actual     int64 // SUM(quantity) of active reservations as observed
}

// ReconcileCounters corrects active_reservations for any tier where the
// counter has drifted from the actual sum of active reservation quantities.
//
// The repair is a compare-and-swap, not a recomputation: the detection query
// reads the counter and the real sum together (one statement, one snapshot),
// and the UPDATE below writes the new value only while the counter still
// holds the value that sum was paired with. Its WHERE clause therefore
// references nothing but the target row's own columns.
//
// That restriction is the whole point, and it is the same rule Decision 27
// established for CreateReservation. An UPDATE that has to wait on a
// concurrent writer's row lock is re-checked by PostgreSQL's EvalPlanQual
// against a *freshly re-read target row* but against the *original snapshot*
// for every other table. A cross-table subquery here (the previous shape)
// therefore wrote back a SUM taken before the concurrent reservation
// committed, pushing the counter below reality — which inflates availability
// and oversells. chk_ts_active_plus_confirmed_le_total cannot catch that: it
// only bounds the counter from above. See
// TestReconcileCounters_ConcurrentBlockedUpdate_NoStaleRowCount.
//
// A losing CAS (0 rows) means a concurrent writer moved the counter, so this
// observation is stale and is dropped rather than forced; the next cleanup
// tick re-observes and retries. Leaving the counter temporarily too high
// undersells, never oversells.
//
// Each tier is corrected by its own statement, so a per-tier UPDATE failing
// its CHECK constraint (reality itself breaks the invariant — possible only
// for rows injected outside the app) only quarantines that one tier, never a
// whole activity's other tiers (observed live pre-tiers, at the activity
// granularity; see docs/runbook.md section 17).
//
// Returns the number of tiers corrected and the IDs of tiers whose
// correction the CHECK constraint rejected — those need manual investigation,
// not retries.
func (r *ReservationRepo) ReconcileCounters(ctx context.Context) (int64, []int64, error) {
	ctx, span := repoTracer.Start(ctx, "ReservationRepo.ReconcileCounters",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	// activity_id joins as well as tier_id so this matches
	// idx_reservations_active_by_tier, and so the repair below can address
	// ticket_stock by its full composite primary key.
	rows, err := r.db.QueryContext(ctx, `
		SELECT ts.activity_id, ts.tier_id, ts.active_reservations,
		       COALESCE(SUM(r.quantity), 0) AS actual
		FROM ticket_stock ts
		LEFT JOIN reservations r
		       ON r.activity_id = ts.activity_id
		      AND r.tier_id     = ts.tier_id
		      AND r.status      = 'active'
		GROUP BY ts.activity_id, ts.tier_id, ts.active_reservations
		HAVING ts.active_reservations != COALESCE(SUM(r.quantity), 0)
		ORDER BY ts.activity_id, ts.tier_id
	`)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return 0, nil, err
	}
	defer rows.Close()

	var drifted []driftedTier
	for rows.Next() {
		var d driftedTier
		if err := rows.Scan(&d.ActivityID, &d.TierID, &d.Counter, &d.Actual); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return 0, nil, err
		}
		drifted = append(drifted, d)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return 0, nil, err
	}

	var fixed int64
	var failed []int64
	for _, d := range drifted {
		// Compare-and-swap. Every column in the WHERE clause belongs to the
		// target row itself, so EvalPlanQual's re-check after a lock wait is
		// evaluated against current reality and correctly declines a stale
		// observation instead of writing it.
		res, err := r.db.ExecContext(ctx, `
			UPDATE ticket_stock
			SET active_reservations = $3
			WHERE activity_id = $1 AND tier_id = $2
			  AND active_reservations = $4
		`, d.ActivityID, d.TierID, d.Actual, d.Counter)
		if err != nil {
			if pqErr, ok := err.(*pq.Error); ok && pqErr.Code == "23514" { // check_violation
				failed = append(failed, d.TierID)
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
