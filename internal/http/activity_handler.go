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
	CreateActivity(ctx context.Context, name string, maxTicketsPerUser *int, tier repository.TierInput) (*repository.Activity, error)
	GetActivity(ctx context.Context, id int64) (*repository.Activity, error)
	ListActivities(ctx context.Context, limit int, afterID *int64) ([]*repository.Activity, bool, error)
	UpdateActivity(ctx context.Context, id int64, name string, maxTicketsPerUser *int) (*repository.Activity, error)
	CreateTier(ctx context.Context, activityID int64, tier repository.TierInput) (*repository.Tier, error)
	UpdateTier(ctx context.Context, activityID, tierID int64, tier repository.TierInput) (*repository.Tier, error)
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

// TierRequest is the request body for a tier nested in CreateActivityRequest
// and for POST /activities/{id}/tiers. Every tier-creating call accepts
// exactly one tier — batch tier creation is not supported.
type TierRequest struct {
	Name         string `json:"name" example:"VIP"`
	TotalTickets int    `json:"total_tickets" example:"100"`
	PriceCents   int64  `json:"price_cents" example:"150000"`
	Currency     string `json:"currency" example:"TWD"`
}

// UpdateTierRequest is the request body for PUT /activities/{id}/tiers/{tierId}.
type UpdateTierRequest struct {
	Name         string `json:"name" example:"VIP"`
	TotalTickets int    `json:"total_tickets" example:"100"`
	PriceCents   int64  `json:"price_cents" example:"150000"`
	Currency     string `json:"currency" example:"TWD"`
}

// validateTierRequest validates one tier's fields and returns the normalized
// repository.TierInput (currency defaulted to "TWD" if empty), or a
// non-empty user-facing message on the first validation failure. Shared by
// CreateActivity's nested tier, CreateTier, and UpdateTier.
func validateTierRequest(name string, totalTickets int, priceCents int64, currencyIn string) (repository.TierInput, string) {
	name, err := validator.RequiredString(name)
	if err != nil {
		return repository.TierInput{}, "tier name is required"
	}
	if err := validator.MaxLength(name, 255); err != nil {
		return repository.TierInput{}, "tier name must be 255 characters or fewer"
	}
	if err := validator.PositiveInt(totalTickets); err != nil {
		return repository.TierInput{}, "tier total_tickets must be greater than 0"
	}
	if err := validator.NonNegativeInt64(priceCents); err != nil {
		return repository.TierInput{}, "tier price_cents must be zero or greater"
	}
	currency := currencyIn
	if currency == "" {
		currency = "TWD"
	} else {
		var cErr error
		currency, cErr = validator.Currency(currency)
		if cErr != nil {
			return repository.TierInput{}, "tier currency must be a 3-letter code"
		}
	}
	return repository.TierInput{Name: name, TotalTickets: totalTickets, PriceCents: priceCents, Currency: currency}, ""
}

// CreateActivityRequest is the request body for POST /activities. Carries
// exactly one tier — an activity needs at least one to have any sellable
// stock; additional tiers are added afterward via POST /activities/{id}/tiers.
type CreateActivityRequest struct {
	Name              string      `json:"name" example:"Concert Night" validate:"max=255"`
	MaxTicketsPerUser *int        `json:"max_tickets_per_user,omitempty" example:"4"`
	Tier              TierRequest `json:"tier"`
}

// CreateActivity creates a new activity together with its first tier (admin only).
//
//	@Summary		Create activity
//	@Description	Create a new ticketed activity with its first ticket tier. Admin only.
//	@Tags			activities
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateActivityRequest	true	"Activity and first tier details"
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
	if req.MaxTicketsPerUser != nil {
		if err := validator.PositiveInt(*req.MaxTicketsPerUser); err != nil {
			writeError(w, "max_tickets_per_user must be greater than 0", http.StatusBadRequest)
			return
		}
	}
	tier, errMsg := validateTierRequest(req.Tier.Name, req.Tier.TotalTickets, req.Tier.PriceCents, req.Tier.Currency)
	if errMsg != "" {
		writeError(w, errMsg, http.StatusBadRequest)
		return
	}

	activity, err := h.repo.CreateActivity(r.Context(), name, req.MaxTicketsPerUser, tier)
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
// Tier-level changes (price, capacity) go through
// PUT /activities/{id}/tiers/{tierId} instead.
type UpdateActivityRequest struct {
	Name              string `json:"name" example:"Concert Night" validate:"max=255"`
	MaxTicketsPerUser *int   `json:"max_tickets_per_user,omitempty" example:"4"`
}

// UpdateActivity updates an activity's own metadata (admin only).
//
//	@Summary		Update activity
//	@Description	Update an activity's name and per-user purchase limit. Admin only.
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
	if req.MaxTicketsPerUser != nil {
		if err := validator.PositiveInt(*req.MaxTicketsPerUser); err != nil {
			writeError(w, "max_tickets_per_user must be greater than 0", http.StatusBadRequest)
			return
		}
	}

	activity, err := h.repo.UpdateActivity(r.Context(), id, name, req.MaxTicketsPerUser)
	if err != nil {
		if errors.Is(err, appErr.ErrActivityNotFound) {
			writeError(w, "activity not found", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "update activity failed", "activity_id", id, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, activity)
}

// CreateTier adds a new ticket tier to an existing activity (admin only).
// This is the first nested-collection endpoint in this API — every other
// nested route is a verb-suffix action on the same resource
// (e.g. /reservations/{id}/confirm), not a child-collection create.
//
//	@Summary		Create tier
//	@Description	Adds one new ticket tier to an existing activity. One tier per call — batch tier creation is not supported.
//	@Tags			activities
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int				true	"Activity ID"	example(1)
//	@Param			body	body		TierRequest		true	"Tier details"
//	@Success		201		{object}	repository.Tier
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Unauthorized"
//	@Failure		403		{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		404		{object}	ErrorResponse	"Activity not found"
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429		{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/activities/{id}/tiers [post]
func (h *ActivityHandler) CreateTier(w http.ResponseWriter, r *http.Request) {
	activityID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || validator.PositiveInt64(activityID) != nil {
		writeError(w, "invalid activity id", http.StatusBadRequest)
		return
	}

	var req TierRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}

	tier, errMsg := validateTierRequest(req.Name, req.TotalTickets, req.PriceCents, req.Currency)
	if errMsg != "" {
		writeError(w, errMsg, http.StatusBadRequest)
		return
	}

	created, err := h.repo.CreateTier(r.Context(), activityID, tier)
	if err != nil {
		if errors.Is(err, appErr.ErrActivityNotFound) {
			writeError(w, "activity not found", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "create tier failed", "activity_id", activityID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, created)
}

// UpdateTier updates one tier's name/price/currency/capacity (admin only).
//
//	@Summary		Update tier
//	@Description	Updates one ticket tier. total_tickets cannot be reduced below what's already confirmed+active for that tier.
//	@Tags			activities
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int					true	"Activity ID"		example(1)
//	@Param			tierId	path		int					true	"Tier ID"			example(1)
//	@Param			body	body		UpdateTierRequest	true	"Updated tier details"
//	@Success		200		{object}	repository.Tier
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Unauthorized"
//	@Failure		403		{object}	ErrorResponse	"Forbidden - admin only"
//	@Failure		404		{object}	ErrorResponse	"Tier not found for this activity"
//	@Failure		409		{object}	ErrorResponse	"total_tickets below current capacity"
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Rate limit exceeded"
//	@Header			429		{string}	Retry-After		"Seconds to wait before retrying"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/activities/{id}/tiers/{tierId} [put]
func (h *ActivityHandler) UpdateTier(w http.ResponseWriter, r *http.Request) {
	activityID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || validator.PositiveInt64(activityID) != nil {
		writeError(w, "invalid activity id", http.StatusBadRequest)
		return
	}
	tierID, err := strconv.ParseInt(chi.URLParam(r, "tierId"), 10, 64)
	if err != nil || validator.PositiveInt64(tierID) != nil {
		writeError(w, "invalid tier id", http.StatusBadRequest)
		return
	}

	var req UpdateTierRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}

	tier, errMsg := validateTierRequest(req.Name, req.TotalTickets, req.PriceCents, req.Currency)
	if errMsg != "" {
		writeError(w, errMsg, http.StatusBadRequest)
		return
	}

	updated, err := h.repo.UpdateTier(r.Context(), activityID, tierID, tier)
	if err != nil {
		if errors.Is(err, appErr.ErrTierNotFound) {
			writeError(w, "tier not found for this activity", http.StatusNotFound)
			return
		}
		if errors.Is(err, appErr.ErrTierCapacityViolation) {
			writeError(w, "total_tickets cannot be less than current confirmed and active reservations for this tier", http.StatusConflict)
			return
		}
		h.logger.ErrorContext(r.Context(), "update tier failed", "activity_id", activityID, "tier_id", tierID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, updated)
}
