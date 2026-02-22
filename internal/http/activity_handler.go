package http

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
)

// ListActivitiesResponse is the response body for GET /activities.
type ListActivitiesResponse struct {
	Total      int                    `json:"total"`
	Activities []*repository.Activity `json:"activities"`
}

type activityRepository interface {
	CreateActivity(ctx context.Context, name string, totalTickets int) (*repository.Activity, error)
	GetActivity(ctx context.Context, id int64) (*repository.Activity, error)
	ListActivities(ctx context.Context, limit, offset int) ([]*repository.Activity, int, error)
}

type ActivityHandler struct {
	repo   activityRepository
	logger *slog.Logger
}

func NewActivityHandler(repo activityRepository, logger *slog.Logger) *ActivityHandler {
	return &ActivityHandler{
		repo:   repo,
		logger: logger.With("handler", "activity"),
	}
}

// CreateActivityRequest is the request body for POST /activities.
type CreateActivityRequest struct {
	Name         string `json:"name" example:"Concert Night"`
	TotalTickets int    `json:"total_tickets" example:"100"`
}

// CreateActivity creates a new activity (admin only).
//
//	@Summary		Create activity
//	@Description	Create a new ticketed activity. Admin only.
//	@Tags			activities
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateActivityRequest	true	"Activity details"
//	@Success		201		{object}	repository.Activity
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Unauthorized"
//	@Failure		403		{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/activities [post]
func (h *ActivityHandler) CreateActivity(w http.ResponseWriter, r *http.Request) {
	var req CreateActivityRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if req.TotalTickets <= 0 {
		http.Error(w, "total_tickets must be greater than 0", http.StatusBadRequest)
		return
	}

	activity, err := h.repo.CreateActivity(r.Context(), req.Name, req.TotalTickets)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "create activity failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(activity)
}

// ListActivities returns a paginated list of activities.
//
//	@Summary		List activities
//	@Description	Returns all activities with pagination support
//	@Tags			activities
//	@Produce		json
//	@Param			limit	query		int	false	"Page size (1-100, default 20)"
//	@Param			offset	query		int	false	"Offset (default 0)"
//	@Success		200		{object}	ListActivitiesResponse
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/activities [get]
func (h *ActivityHandler) ListActivities(w http.ResponseWriter, r *http.Request) {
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

	activities, total, err := h.repo.ListActivities(r.Context(), limit, offset)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list activities failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if activities == nil {
		activities = []*repository.Activity{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ListActivitiesResponse{Total: total, Activities: activities})
}

// GetActivity returns a single activity by ID.
//
//	@Summary		Get activity
//	@Description	Returns a single activity by its numeric ID
//	@Tags			activities
//	@Produce		json
//	@Param			id	path		int					true	"Activity ID"	example(1)
//	@Success		200	{object}	repository.Activity
//	@Failure		400	{object}	ErrorResponse	"Invalid activity id"
//	@Failure		404	{object}	ErrorResponse	"Activity not found"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/activities/{id} [get]
func (h *ActivityHandler) GetActivity(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid activity id", http.StatusBadRequest)
		return
	}

	activity, err := h.repo.GetActivity(r.Context(), id)
	if err != nil {
		if errors.Is(err, appErr.ErrActivityNotFound) {
			http.Error(w, "activity not found", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "get activity failed", "activity_id", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(activity)
}
