package repository

import (
	"database/sql"

	appErr "ticket-system/internal/errors"
)

type OrderRepo struct {
	db *sql.DB
}

func NewOrderRepo(db *sql.DB) *OrderRepo {
	return &OrderRepo{db: db}
}

func (r *OrderRepo) TryCreateOrder(activityID int) error {
	res, err := r.db.Exec(`
		UPDATE activities
		SET remaining_tickets = remaining_tickets - 1
		WHERE id = $1 AND remaining_tickets > 0
	`, activityID)

	if err != nil {
		return err
	}

	affected, _ := res.RowsAffected()
	if affected == 0 {
		return appErr.ErrSoldOut
	}

	_, err = r.db.Exec(`
		INSERT INTO orders (activity_id, status)
		VALUES ($1, 'pending')
	`, activityID)

	return err
}
