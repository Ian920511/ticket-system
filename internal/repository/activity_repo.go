package repository

import (
	"context"
	"database/sql"

	appErr "ticket-system/internal/errors"
)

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
	var a Activity
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO activities (name, total_tickets, remaining_tickets, confirmed_tickets, active_reservations)
		VALUES ($1, $2, $2, 0, 0)
		RETURNING id, name, total_tickets, confirmed_tickets, active_reservations
	`, name, totalTickets).Scan(&a.ID, &a.Name, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations)
	if err != nil {
		return nil, err
	}
	a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
	return &a, nil
}

func (r *ActivityRepo) GetActivity(ctx context.Context, id int64) (*Activity, error) {
	var a Activity
	err := r.db.QueryRowContext(ctx, `
		SELECT id, name, total_tickets, confirmed_tickets, active_reservations
		FROM activities
		WHERE id = $1
	`, id).Scan(&a.ID, &a.Name, &a.TotalTickets, &a.ConfirmedTickets, &a.ActiveReservations)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, appErr.ErrActivityNotFound
		}
		return nil, err
	}
	a.AvailableTickets = a.TotalTickets - a.ConfirmedTickets - a.ActiveReservations
	return &a, nil
}
