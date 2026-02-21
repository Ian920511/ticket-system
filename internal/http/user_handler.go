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

// reservationEntry is the view returned in GET /users/me.
type reservationEntry struct {
	ID         uuid.UUID `json:"id"`
	ActivityID int64     `json:"activity_id"`
	ExpiresAt  time.Time `json:"expires_at"`
	CreatedAt  time.Time `json:"created_at"`
}

// orderEntry is the view returned in GET /users/me.
type orderEntry struct {
	ID            int64     `json:"id"`
	ActivityID    int64     `json:"activity_id"`
	ReservationID uuid.UUID `json:"reservation_id"`
	CreatedAt     time.Time `json:"created_at"`
}

type meResponse struct {
	ID           uuid.UUID          `json:"id"`
	Email        string             `json:"email"`
	Role         string             `json:"role"`
	Reservations []reservationEntry `json:"reservations"`
	Orders       []orderEntry       `json:"orders"`
}

// GetMe returns the authenticated user's profile, active reservations, and confirmed orders.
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

	reservations := []reservationEntry{}
	for resRows.Next() {
		var e reservationEntry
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
		SELECT o.id, o.activity_id, o.reservation_id, o.created_at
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

	orders := []orderEntry{}
	for ordRows.Next() {
		var e orderEntry
		if err := ordRows.Scan(&e.ID, &e.ActivityID, &e.ReservationID, &e.CreatedAt); err != nil {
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

	resp := meResponse{
		ID:           user.ID,
		Email:        user.Email,
		Role:         user.Role,
		Reservations: reservations,
		Orders:       orders,
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

type listUsersResponse struct {
	Total int              `json:"total"`
	Users []adminUserView  `json:"users"`
}

type adminUserView struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// ListUsers returns all users (admin only).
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

	views := make([]adminUserView, 0, len(users))
	for _, u := range users {
		views = append(views, adminUserView{
			ID:        u.ID,
			Email:     u.Email,
			Role:      u.Role,
			Status:    u.Status,
			CreatedAt: u.CreatedAt,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(listUsersResponse{Total: total, Users: views})
}

// BanUser sets a user's status to 'banned' (admin only).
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
