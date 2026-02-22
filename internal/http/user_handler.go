package http

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/repository"
)

type userRepository2 interface {
	GetUserByID(ctx context.Context, id uuid.UUID) (*repository.User, error)
	UpdateUserStatus(ctx context.Context, id uuid.UUID, status string) error
	ListUsers(ctx context.Context, limit, offset int) ([]*repository.User, int, error)
}

type UserHandler struct {
	repo   userRepository2
	db     *sql.DB
	logger *slog.Logger
}

func NewUserHandler(repo userRepository2, db *sql.DB, logger *slog.Logger) *UserHandler {
	return &UserHandler{
		repo:   repo,
		db:     db,
		logger: logger.With("handler", "user"),
	}
}

// ReservationEntry is the view returned in GET /users/me.
type ReservationEntry struct {
	ID         uuid.UUID `json:"id" example:"550e8400-e29b-41d4-a716-446655440000"`
	ActivityID int64     `json:"activity_id" example:"1"`
	ExpiresAt  time.Time `json:"expires_at"`
	CreatedAt  time.Time `json:"created_at"`
}

// OrderEntry is the view returned in GET /users/me.
type OrderEntry struct {
	ID         int64     `json:"id" example:"42"`
	ActivityID int64     `json:"activity_id" example:"1"`
	CreatedAt  time.Time `json:"created_at"`
}

// MeResponse is the response body for GET /users/me.
type MeResponse struct {
	ID           uuid.UUID          `json:"id" example:"550e8400-e29b-41d4-a716-446655440000"`
	Email        string             `json:"email" example:"user@example.com"`
	Role         string             `json:"role" example:"user"`
	Reservations []ReservationEntry `json:"reservations"`
	Orders       []OrderEntry       `json:"orders"`
}

// GetMe returns the authenticated user's profile, active reservations, and confirmed orders.
//
//	@Summary		Get current user
//	@Description	Returns the authenticated user's profile along with their active reservations and confirmed orders
//	@Tags			users
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	MeResponse
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/users/me [get]
func (h *UserHandler) GetMe(w http.ResponseWriter, r *http.Request) {
	user := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)

	// Fetch active reservations
	resRows, err := h.db.QueryContext(r.Context(), `
		SELECT id, activity_id, expires_at, created_at
		FROM reservations
		WHERE user_id = $1 AND status = 'active'
		ORDER BY created_at DESC
	`, user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "query reservations failed", "error", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}
	defer resRows.Close()

	reservations := []ReservationEntry{}
	for resRows.Next() {
		var e ReservationEntry
		if err := resRows.Scan(&e.ID, &e.ActivityID, &e.ExpiresAt, &e.CreatedAt); err != nil {
			h.logger.ErrorContext(r.Context(), "scan reservation failed", "error", err)
			http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
			return
		}
		reservations = append(reservations, e)
	}
	if err := resRows.Err(); err != nil {
		h.logger.ErrorContext(r.Context(), "reservations rows error", "error", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}

	// Fetch confirmed orders
	ordRows, err := h.db.QueryContext(r.Context(), `
		SELECT o.id, o.activity_id, o.created_at
		FROM orders o
		WHERE o.user_id = $1
		ORDER BY o.created_at DESC
	`, user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "query orders failed", "error", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}
	defer ordRows.Close()

	orders := []OrderEntry{}
	for ordRows.Next() {
		var e OrderEntry
		if err := ordRows.Scan(&e.ID, &e.ActivityID, &e.CreatedAt); err != nil {
			h.logger.ErrorContext(r.Context(), "scan order failed", "error", err)
			http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
			return
		}
		orders = append(orders, e)
	}
	if err := ordRows.Err(); err != nil {
		h.logger.ErrorContext(r.Context(), "orders rows error", "error", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}

	resp := MeResponse{
		ID:           user.ID,
		Email:        user.Email,
		Role:         user.Role,
		Reservations: reservations,
		Orders:       orders,
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// AdminUserView is the user representation returned in admin endpoints.
type AdminUserView struct {
	ID        uuid.UUID `json:"id" example:"550e8400-e29b-41d4-a716-446655440000"`
	Email     string    `json:"email" example:"user@example.com"`
	Role      string    `json:"role" example:"user"`
	Status    string    `json:"status" example:"active"`
	CreatedAt time.Time `json:"created_at"`
}

// ListUsersResponse is the response body for GET /admin/users.
type ListUsersResponse struct {
	Total int             `json:"total"`
	Users []AdminUserView `json:"users"`
}

// ListUsers returns all users (admin only).
//
//	@Summary		List users
//	@Description	Returns all registered users with pagination. Admin only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			limit	query		int	false	"Page size (1-100, default 20)"
//	@Param			offset	query		int	false	"Offset (default 0)"
//	@Success		200		{object}	ListUsersResponse
//	@Failure		401		{object}	ErrorResponse	"Unauthorized"
//	@Failure		403		{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/admin/users [get]
func (h *UserHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	limit := 20
	offset := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}

	users, total, err := h.repo.ListUsers(r.Context(), limit, offset)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list users failed", "error", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}

	views := make([]AdminUserView, 0, len(users))
	for _, u := range users {
		views = append(views, AdminUserView{
			ID:        u.ID,
			Email:     u.Email,
			Role:      u.Role,
			Status:    u.Status,
			CreatedAt: u.CreatedAt,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ListUsersResponse{Total: total, Users: views})
}

// BanUser sets a user's status to 'banned' (admin only).
//
//	@Summary		Ban user
//	@Description	Sets a user's status to banned. Admin only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		200	"OK"
//	@Failure		400	{object}	ErrorResponse	"Invalid user id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		404	{object}	ErrorResponse	"User not found"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/users/{id}/ban [post]
func (h *UserHandler) BanUser(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, `{"error":"invalid user id"}`, http.StatusBadRequest)
		return
	}

	if err := h.repo.UpdateUserStatus(r.Context(), id, "banned"); err != nil {
		if errors.Is(err, appErr.ErrUserNotFound) {
			http.Error(w, `{"error":"user not found"}`, http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "ban user failed", "user_id", id, "error", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// UnbanUser sets a user's status back to 'active' (admin only).
//
//	@Summary		Unban user
//	@Description	Sets a user's status back to active. Admin only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		200	"OK"
//	@Failure		400	{object}	ErrorResponse	"Invalid user id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		404	{object}	ErrorResponse	"User not found"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/users/{id}/ban [delete]
func (h *UserHandler) UnbanUser(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, `{"error":"invalid user id"}`, http.StatusBadRequest)
		return
	}

	if err := h.repo.UpdateUserStatus(r.Context(), id, "active"); err != nil {
		if errors.Is(err, appErr.ErrUserNotFound) {
			http.Error(w, `{"error":"user not found"}`, http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "unban user failed", "user_id", id, "error", err)
		http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}
