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

type listActivitiesResponse struct {
	Total      int                  `json:"total"`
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

type createActivityRequest struct {
	Name         string `json:"name"`
	TotalTickets int    `json:"total_tickets"`
}

func (h *ActivityHandler) CreateActivity(w http.ResponseWriter, r *http.Request) {
	var req createActivityRequest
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
	_ = json.NewEncoder(w).Encode(listActivitiesResponse{Total: total, Activities: activities})
}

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
