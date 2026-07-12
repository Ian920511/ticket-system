package http

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/repository"
	"ticket-system/internal/validator"
)

type userProfileRepository interface {
	GetUserByID(ctx context.Context, id uuid.UUID) (*repository.User, error)
	UpdateUserStatus(ctx context.Context, id uuid.UUID, status string) error
	BanUserAndRevokeTokens(ctx context.Context, id uuid.UUID) error
	UpdateUserRole(ctx context.Context, id uuid.UUID, newRole string) error
	ListUsers(ctx context.Context, limit, offset int) ([]*repository.User, int, error)
	GetActiveReservations(ctx context.Context, userID uuid.UUID) ([]repository.UserReservation, error)
	GetUserOrders(ctx context.Context, userID uuid.UUID) ([]repository.UserOrder, error)
}

type UserHandler struct {
	repo   userProfileRepository
	logger *slog.Logger
}

func NewUserHandler(repo userProfileRepository, logger *slog.Logger) *UserHandler {
	return &UserHandler{
		repo:   repo,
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
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/users/me [get]
func (h *UserHandler) GetMe(w http.ResponseWriter, r *http.Request) {
	user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
	if !ok {
		writeError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	resvs, err := h.repo.GetActiveReservations(r.Context(), user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "query reservations failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	ords, err := h.repo.GetUserOrders(r.Context(), user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "query orders failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	reservations := make([]ReservationEntry, len(resvs))
	for i, rv := range resvs {
		reservations[i] = ReservationEntry{
			ID:         rv.ID,
			ActivityID: rv.ActivityID,
			ExpiresAt:  rv.ExpiresAt,
			CreatedAt:  rv.CreatedAt,
		}
	}

	orders := make([]OrderEntry, len(ords))
	for i, o := range ords {
		orders[i] = OrderEntry{
			ID:         o.ID,
			ActivityID: o.ActivityID,
			CreatedAt:  o.CreatedAt,
		}
	}

	writeJSON(w, http.StatusOK, MeResponse{
		ID:           user.ID,
		Email:        user.Email,
		Role:         user.Role,
		Reservations: reservations,
		Orders:       orders,
	})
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
	limit, offset := validator.Pagination(
		r.URL.Query().Get("limit"),
		r.URL.Query().Get("offset"),
	)

	users, total, err := h.repo.ListUsers(r.Context(), limit, offset)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list users failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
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

	writeJSON(w, http.StatusOK, ListUsersResponse{Total: total, Users: views})
}

// BanUser sets a user's status to 'banned' (admin only).
//
//	@Summary		Ban user
//	@Description	Sets a user's status to banned. Admin only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		204	"No Content"
//	@Failure		400	{object}	ErrorResponse	"Invalid user id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Forbidden - admin only or self-ban"
//	@Failure		404	{object}	ErrorResponse	"User not found"
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/users/{id}/ban [post]
func (h *UserHandler) BanUser(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, "invalid user id", http.StatusBadRequest)
		return
	}

	if caller, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser); ok && caller.ID == id {
		writeError(w, "cannot ban yourself", http.StatusForbidden)
		return
	}

	if err := h.repo.BanUserAndRevokeTokens(r.Context(), id); err != nil {
		if errors.Is(err, appErr.ErrUserNotFound) {
			writeError(w, "user not found", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "ban user failed", "user_id", id, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// UnbanUser sets a user's status back to 'active' (admin only).
//
//	@Summary		Unban user
//	@Description	Sets a user's status back to active. Admin only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Success		204	"No Content"
//	@Failure		400	{object}	ErrorResponse	"Invalid user id"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		404	{object}	ErrorResponse	"User not found"
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/users/{id}/ban [delete]
func (h *UserHandler) UnbanUser(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, "invalid user id", http.StatusBadRequest)
		return
	}

	if err := h.repo.UpdateUserStatus(r.Context(), id, "active"); err != nil {
		if errors.Is(err, appErr.ErrUserNotFound) {
			writeError(w, "user not found", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "unban user failed", "user_id", id, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// UpdateUserRoleRequest is the request body for POST /users/{id}/role.
type UpdateUserRoleRequest struct {
	Role string `json:"role" validate:"required,oneof=user admin" example:"admin"`
}

// UpdateUserRole promotes or demotes a user (admin only). Demoting an admin
// revokes all of their active refresh tokens in the same transaction, so the
// blast radius of continuing to hold admin access is bounded by the (short)
// remaining life of any access token they already hold, not by the refresh
// token's much longer TTL.
//
//	@Summary		Update user role
//	@Description	Promotes or demotes a user between "user" and "admin". Admin only. Demoting an admin revokes their refresh tokens.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path	string					true	"User UUID"	example("550e8400-e29b-41d4-a716-446655440000")
//	@Param			body	body	UpdateUserRoleRequest	true	"New role"
//	@Success		204	"No Content"
//	@Failure		400	{object}	ErrorResponse	"Invalid user id or role"
//	@Failure		401	{object}	ErrorResponse	"Unauthorized"
//	@Failure		403	{object}	ErrorResponse	"Forbidden - admin only or self-change"
//	@Failure		404	{object}	ErrorResponse	"User not found"
//	@Failure		413	{object}	ErrorResponse	"Request body too large"
//	@Failure		429	{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429	{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/users/{id}/role [post]
func (h *UserHandler) UpdateUserRole(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, "invalid user id", http.StatusBadRequest)
		return
	}

	var req UpdateUserRoleRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}
	if req.Role != "user" && req.Role != "admin" {
		writeError(w, `role must be "user" or "admin"`, http.StatusBadRequest)
		return
	}

	if caller, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser); ok && caller.ID == id {
		writeError(w, "cannot change your own role", http.StatusForbidden)
		return
	}

	if err := h.repo.UpdateUserRole(r.Context(), id, req.Role); err != nil {
		if errors.Is(err, appErr.ErrUserNotFound) {
			writeError(w, "user not found", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "update user role failed", "user_id", id, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
