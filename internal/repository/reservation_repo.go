package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
)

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

func (r *ReservationRepo) CreateReservation(ctx context.Context, activityID int, ttl time.Duration) (uuid.UUID, error) {
	id := uuid.New()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback()

	//檢查 availability
	var newActive int
	err = tx.QueryRowContext(ctx, `
		UPDATE activities
		SET active_reservations = active_reservations + 1
		WHERE id = $1
		  AND (total_tickets - confirmed_tickets - active_reservations) > 0
		RETURNING active_reservations
	`, activityID).Scan(&newActive)

	if err != nil {
		if err == sql.ErrNoRows {
			return uuid.Nil, appErr.ErrSoldOut
		}
		return uuid.Nil, err
	}

	//建立 reservation
	_, err = tx.ExecContext(ctx, `
		INSERT INTO reservations (id, activity_id, status, expires_at)
		VALUES ($1, $2, 'active', now() + ($3 * interval '1 second'))
	`, id, activityID, int64(ttl.Seconds()))

	if err != nil {
		return uuid.Nil, err
	}

	if err := tx.Commit(); err != nil {
		return uuid.Nil, err
	}

	return id, nil
}

func (r *ReservationRepo) ConfirmReservation(ctx context.Context, reservationID uuid.UUID) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	//reservation：active -> confirmed
	var activityID int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'confirmed'
		WHERE id = $1
		  AND status = 'active'
		  AND expires_at > now()
		RETURNING activity_id
	`, reservationID).Scan(&activityID)

	if err != nil {
		if err == sql.ErrNoRows {
			return appErr.ErrReservationExpired
		}
		return err
	}

	// activities：confirmed +1 / active -1
	res, err := tx.ExecContext(ctx, `
		UPDATE activities
		SET confirmed_tickets = confirmed_tickets + 1,
		    active_reservations = active_reservations - 1
		WHERE id = $1
		  AND confirmed_tickets < total_tickets
		  AND active_reservations > 0
	`, activityID)

	if err != nil {
		return err
	}

	rows, _ := res.RowsAffected()
	if rows == 0 {
		return appErr.ErrSoldOut
	}

	//update reservation
	_, err = tx.ExecContext(ctx, `
		UPDATE reservations
		SET status = 'confirmed'
		WHERE id = $1
	`, reservationID)

	if err != nil {
		return err
	}

	// create order
	_, err = tx.ExecContext(ctx, `
		INSERT INTO orders (reservation_id, activity_id, status)
		VALUES ($1, $2, 'created')
		ON CONFLICT (reservation_id) DO NOTHING
	`, reservationID, activityID)

	if err != nil {
		return err
	}

	return tx.Commit()
}

func (r *ReservationRepo) FindExpiredReservations(
	ctx context.Context,
	limit int,
) ([]uuid.UUID, error) {

	rows, err := r.db.QueryContext(ctx, `
		SELECT id
		FROM reservations
		WHERE status = 'active'
		  AND expires_at < now()
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}

	return ids, nil
}

func (r *ReservationRepo) ExpireReservation(
	ctx context.Context,
	reservationID uuid.UUID,
) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	//active -> expired
	var activityID int64
	err = tx.QueryRowContext(ctx, `
		UPDATE reservations
		SET status = 'expired'
		WHERE id = $1
		  AND status = 'active'
		  AND expires_at <= now()
		RETURNING activity_id
	`, reservationID).Scan(&activityID)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}

	//activities：active -1
	_, err = tx.ExecContext(ctx, `
		UPDATE activities
		SET active_reservations = active_reservations - 1
		WHERE id = $1
		  AND active_reservations > 0
	`, activityID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func (r *ReservationRepo) ExpireReservationsBatch(ctx context.Context, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	//Pick expired active rows (lock them), update them to expired, and return grouped counts per activity
	rows, err := tx.QueryContext(ctx, `
		WITH picked AS (
			SELECT id, activity_id
			FROM reservations
			WHERE status = 'active'
			  AND expires_at <= now()
			ORDER BY expires_at
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		),
		updated AS (
			UPDATE reservations r
			SET status = 'expired'
			FROM picked p
			WHERE r.id = p.id
			RETURNING p.activity_id
		)
		SELECT activity_id, COUNT(*) AS cnt
		FROM updated
		GROUP BY activity_id
	`, limit)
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
			UPDATE activities
			SET active_reservations = active_reservations - $2
			WHERE id = $1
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
