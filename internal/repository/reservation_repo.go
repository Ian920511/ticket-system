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

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback()

	//檢查 availability
	var available int
	err = tx.QueryRowContext(ctx, `
		SELECT 
			a.total_tickets - a.confirmed_tickets -
			COALESCE((
				SELECT COUNT(*)
				FROM reservations r
				WHERE r.activity_id = a.id
				AND r.status = 'active'
			), 0)
		FROM activities a
		WHERE a.id = $1
		FOR UPDATE
	`, activityID).Scan(&available)

	if err != nil {
		return uuid.Nil, err
	}

	if available <= 0 {
		return uuid.Nil, appErr.ErrSoldOut
	}

	//建立 reservation
	_, err = tx.ExecContext(ctx, `
		INSERT INTO reservations (id, activity_id, status, expires_at)
		VALUES ($1, $2, 'active', now() + $3::interval)
	`, id, activityID, ttl.String())

	if err != nil {
		return uuid.Nil, err
	}

	if err := tx.Commit(); err != nil {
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

	//lock activity row
	var activityID int64
	err = tx.QueryRowContext(ctx, `
		SELECT activity_id
		FROM reservations
		WHERE id = $1
		  AND status = 'active'
		  AND expires_at > now()
		FOR UPDATE
	`, reservationID).Scan(&activityID)

	if err != nil {
		return appErr.ErrReservationExpired
	}

	// increment confirmed_tickets
	res, err := tx.ExecContext(ctx, `
		UPDATE activities
		SET confirmed_tickets = confirmed_tickets + 1
		WHERE id = $1
		  AND confirmed_tickets < total_tickets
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

	_, err := r.db.ExecContext(ctx, `
		UPDATE reservations
		SET status = 'expired'
		WHERE id = $1
		  AND status = 'active'
		  AND expires_at < now()
	`, reservationID)

	return err
}
