package http

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
	"ticket-system/internal/validator"
)

// ActivitiesNextCursor carries the after_id value for the next page.
type ActivitiesNextCursor struct {
	AfterID int64 `json:"after_id"`
}

// ListActivitiesResponse is the response body for GET /activities.
type ListActivitiesResponse struct {
	Activities []*repository.Activity `json:"activities"`
	NextCursor *ActivitiesNextCursor  `json:"next_cursor"`
}

type activityRepository interface {
	CreateActivity(ctx context.Context, name string, totalTickets int, priceCents int64, currency string) (*repository.Activity, error)
	GetActivity(ctx context.Context, id int64) (*repository.Activity, error)
	ListActivities(ctx context.Context, limit int, afterID *int64) ([]*repository.Activity, bool, error)
	UpdateActivity(ctx context.Context, id int64, name string, totalTickets int, priceCents int64, currency string) (*repository.Activity, error)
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
	Name         string `json:"name" example:"Concert Night" validate:"max=255"`
	TotalTickets int    `json:"total_tickets" example:"100"`
	PriceCents   int64  `json:"price_cents" example:"150000"`
	Currency     string `json:"currency" example:"TWD"`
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
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429		{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/activities [post]
func (h *ActivityHandler) CreateActivity(w http.ResponseWriter, r *http.Request) {
	var req CreateActivityRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}

	name, err := validator.RequiredString(req.Name)
	if err != nil {
		writeError(w, "name is required", http.StatusBadRequest)
		return
	}
	if err := validator.MaxLength(name, 255); err != nil {
		writeError(w, "name must be 255 characters or fewer", http.StatusBadRequest)
		return
	}
	if err := validator.PositiveInt(req.TotalTickets); err != nil {
		writeError(w, "total_tickets must be greater than 0", http.StatusBadRequest)
		return
	}
	if err := validator.NonNegativeInt64(req.PriceCents); err != nil {
		writeError(w, "price_cents must be zero or greater", http.StatusBadRequest)
		return
	}
	currency := req.Currency
	if currency == "" {
		currency = "TWD"
	} else {
		var cErr error
		currency, cErr = validator.Currency(currency)
		if cErr != nil {
			writeError(w, "currency must be a 3-letter code", http.StatusBadRequest)
			return
		}
	}

	activity, err := h.repo.CreateActivity(r.Context(), name, req.TotalTickets, req.PriceCents, currency)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "create activity failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, activity)
}

// ListActivities returns a keyset-paginated list of activities.
//
//	@Summary		List activities
//	@Description	Returns activities ordered newest first, using keyset (cursor) pagination
//	@Tags			activities
//	@Produce		json
//	@Param			limit		query		int	false	"Page size (1-100, default 20)"
//	@Param			after_id	query		int	false	"Return activities with id less than this value (from a previous response's next_cursor)"
//	@Success		200			{object}	ListActivitiesResponse
//	@Failure		500			{object}	ErrorResponse	"Internal error"
//	@Router			/activities [get]
func (h *ActivityHandler) ListActivities(w http.ResponseWriter, r *http.Request) {
	limit := validator.Limit(r.URL.Query().Get("limit"))
	afterID := validator.OptionalInt64(r.URL.Query().Get("after_id"))

	activities, hasMore, err := h.repo.ListActivities(r.Context(), limit, afterID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list activities failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	var nextCursor *ActivitiesNextCursor
	if hasMore && len(activities) > 0 {
		nextCursor = &ActivitiesNextCursor{AfterID: activities[len(activities)-1].ID}
	}
	writeJSON(w, http.StatusOK, ListActivitiesResponse{Activities: activities, NextCursor: nextCursor})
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
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || validator.PositiveInt64(id) != nil {
		writeError(w, "invalid activity id", http.StatusBadRequest)
		return
	}

	activity, err := h.repo.GetActivity(r.Context(), id)
	if err != nil {
		if errors.Is(err, appErr.ErrActivityNotFound) {
			writeError(w, "activity not found", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "get activity failed", "activity_id", id, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, activity)
}

// UpdateActivityRequest is the request body for PUT /activities/{id}.
type UpdateActivityRequest struct {
	Name         string `json:"name" example:"Concert Night" validate:"max=255"`
	TotalTickets int    `json:"total_tickets" example:"100"`
	PriceCents   int64  `json:"price_cents" example:"150000"`
	Currency     string `json:"currency" example:"TWD"`
}

// UpdateActivity updates an existing activity (admin only).
//
//	@Summary		Update activity
//	@Description	Update an activity's name and total_tickets. Admin only.
//	@Tags			activities
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int						true	"Activity ID"	example(1)
//	@Param			body	body		UpdateActivityRequest	true	"Updated activity details"
//	@Success		200		{object}	repository.Activity
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Unauthorized"
//	@Failure		403		{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		404		{object}	ErrorResponse	"Activity not found"
//	@Failure		409		{object}	ErrorResponse	"total_tickets below current capacity"
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429		{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/activities/{id} [put]
func (h *ActivityHandler) UpdateActivity(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || validator.PositiveInt64(id) != nil {
		writeError(w, "invalid activity id", http.StatusBadRequest)
		return
	}

	var req UpdateActivityRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}

	name, err := validator.RequiredString(req.Name)
	if err != nil {
		writeError(w, "name is required", http.StatusBadRequest)
		return
	}
	if err := validator.MaxLength(name, 255); err != nil {
		writeError(w, "name must be 255 characters or fewer", http.StatusBadRequest)
		return
	}
	if err := validator.PositiveInt(req.TotalTickets); err != nil {
		writeError(w, "total_tickets must be greater than 0", http.StatusBadRequest)
		return
	}
	if err := validator.NonNegativeInt64(req.PriceCents); err != nil {
		writeError(w, "price_cents must be zero or greater", http.StatusBadRequest)
		return
	}
	currency := req.Currency
	if currency == "" {
		currency = "TWD"
	} else {
		var cErr error
		currency, cErr = validator.Currency(currency)
		if cErr != nil {
			writeError(w, "currency must be a 3-letter code", http.StatusBadRequest)
			return
		}
	}

	activity, err := h.repo.UpdateActivity(r.Context(), id, name, req.TotalTickets, req.PriceCents, currency)
	if err != nil {
		if errors.Is(err, appErr.ErrActivityNotFound) {
			writeError(w, "activity not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, appErr.ErrActivityCapacityViolation) {
			writeError(w, "total_tickets cannot be less than current confirmed and active reservations", http.StatusConflict)
			return
		}
		h.logger.ErrorContext(r.Context(), "update activity failed", "activity_id", id, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, activity)
}
