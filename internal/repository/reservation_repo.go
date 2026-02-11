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

func (r *ReservationRepo) CreateReservation(ctx context.Context, activityID int, ttl time.Duration) (uuid.UUID, error) {
	id := uuid.New()

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO reservations (id, activity_id, status, expires_at)
		SELECT $1, $2, 'active', now() + $3
		WHERE EXISTS (
			SELECT 1 FROM activities WHERE id = $2 AND remaining_tickets > 0
		)
	`, id, activityID, ttl)

	if err != nil {
		return uuid.Nil, err
	}

	return id, nil
}

func (r *ReservationRepo) ConfirmReservation(ctx context.Context, reservationID uuid.UUID) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// update reservation status from active to confirmed
	res, err := tx.Exec(`
		UPDATE reservations
		SET status = 'confirmed'
		WHERE id = $1
		  AND status = 'active'
		  AND expires_at > now()
	`, reservationID)
	if err != nil {
		return err
	}

	rows, _ := res.RowsAffected()
	if rows == 0 {
		return appErr.ErrReservationExpired
	}

	// deduct inventory (guaranteed to be > 0)
	res, err = tx.Exec(`
		UPDATE activities
		SET remaining_tickets = remaining_tickets - 1
		WHERE id = (
			SELECT activity_id FROM reservations WHERE id = $1
		)
		  AND remaining_tickets > 0
	`, reservationID)
	if err != nil {
		return err
	}

	rows, _ = res.RowsAffected()
	if rows == 0 {
		return appErr.ErrSoldOut
	}

	// create order
	_, err = tx.Exec(`
		INSERT INTO orders (reservation_id, activity_id, status)
		SELECT id, activity_id, 'created'
		FROM reservations
		WHERE id = $1
		ON CONFLICT (reservation_id) DO NOTHING;
	`, reservationID)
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

	_, err := r.db.ExecContext(ctx, `
		UPDATE reservations
		SET status = 'expired'
		WHERE id = $1
		  AND status = 'active'
		  AND expires_at < now()
	`, reservationID)

	return err
}
