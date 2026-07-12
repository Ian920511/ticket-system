package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	appErr "ticket-system/internal/errors"
	apphttp "ticket-system/internal/http"
	"ticket-system/internal/repository"
)

// ── Mock repo ─────────────────────────────────────────────────────────────────

type mockActivityRepository struct {
	createErr        error
	createActivity   *repository.Activity
	getErr           error
	getActivity      *repository.Activity
	listErr          error
	listActivities   []*repository.Activity
	listHasMore      bool
	listCapturedLim  int
	listCapturedAfID *int64
	updateErr        error
	updateActivity   *repository.Activity
	createTierErr    error
	createTier       *repository.Tier
	updateTierErr    error
	updateTier       *repository.Tier
}

func (m *mockActivityRepository) CreateActivity(_ context.Context, _ string, _ *int, _ repository.TierInput) (*repository.Activity, error) {
	return m.createActivity, m.createErr
}

func (m *mockActivityRepository) GetActivity(_ context.Context, _ int64) (*repository.Activity, error) {
	return m.getActivity, m.getErr
}

func (m *mockActivityRepository) ListActivities(_ context.Context, limit int, afterID *int64) ([]*repository.Activity, bool, error) {
	m.listCapturedLim = limit
	m.listCapturedAfID = afterID
	if m.listErr != nil {
		return nil, false, m.listErr
	}
	return m.listActivities, m.listHasMore, nil
}

func (m *mockActivityRepository) UpdateActivity(_ context.Context, _ int64, _ string, _ *int) (*repository.Activity, error) {
	return m.updateActivity, m.updateErr
}

func (m *mockActivityRepository) CreateTier(_ context.Context, _ int64, _ repository.TierInput) (*repository.Tier, error) {
	return m.createTier, m.createTierErr
}

func (m *mockActivityRepository) UpdateTier(_ context.Context, _ int64, _ int64, _ repository.TierInput) (*repository.Tier, error) {
	return m.updateTier, m.updateTierErr
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func postCreateActivity(t *testing.T, body string, repo *mockActivityRepository) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewActivityHandler(repo, noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/activities", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.CreateActivity(rr, req)
	return rr
}

func getActivityByID(t *testing.T, id string, repo *mockActivityRepository) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewActivityHandler(repo, noopLogger())
	r := chi.NewRouter()
	r.Get("/activities/{id}", handler.GetActivity)
	req := httptest.NewRequest(http.MethodGet, "/activities/"+id, nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func postCreateTier(t *testing.T, activityID string, body string, repo *mockActivityRepository) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewActivityHandler(repo, noopLogger())
	r := chi.NewRouter()
	r.Post("/activities/{id}/tiers", handler.CreateTier)
	req := httptest.NewRequest(http.MethodPost, "/activities/"+activityID+"/tiers", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func putUpdateTier(t *testing.T, activityID, tierID string, body string, repo *mockActivityRepository) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewActivityHandler(repo, noopLogger())
	r := chi.NewRouter()
	r.Put("/activities/{id}/tiers/{tierId}", handler.UpdateTier)
	req := httptest.NewRequest(http.MethodPut, "/activities/"+activityID+"/tiers/"+tierID, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

// ── CreateActivity ────────────────────────────────────────────────────────────

func TestCreateActivity_Success(t *testing.T) {
	activity := &repository.Activity{
		ID:               1,
		Name:             "Concert",
		TotalTickets:     100,
		AvailableTickets: 100,
	}
	repo := &mockActivityRepository{createActivity: activity}

	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"General","total_tickets":100}}`, repo)

	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}

	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ID != activity.ID {
		t.Errorf("expected id %d, got %d", activity.ID, resp.ID)
	}
	if resp.Name != activity.Name {
		t.Errorf("expected name %q, got %q", activity.Name, resp.Name)
	}
	if resp.TotalTickets != activity.TotalTickets {
		t.Errorf("expected total_tickets %d, got %d", activity.TotalTickets, resp.TotalTickets)
	}
}

func TestCreateActivity_InvalidJSON(t *testing.T) {
	rr := postCreateActivity(t, `not-json`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_EmptyName(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"","tier":{"name":"General","total_tickets":10}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

// TestCreateActivity_MissingTier proves the tier object is mandatory —
// omitting it entirely leaves total_tickets at its zero value, which the
// shared tier validation rejects just like an explicit total_tickets:0 would.
func TestCreateActivity_MissingTier(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert"}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_TierNameEmpty(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"","total_tickets":10}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_ZeroTierTotalTickets(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"General","total_tickets":0}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_NegativeTierTotalTickets(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"General","total_tickets":-1}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_WithPrice(t *testing.T) {
	activity := &repository.Activity{
		ID:   1,
		Name: "Concert",
		Tiers: []*repository.Tier{
			{ID: 1, ActivityID: 1, Name: "General", PriceCents: 150000, Currency: "TWD", TotalTickets: 100, AvailableTickets: 100},
		},
		TotalTickets:     100,
		AvailableTickets: 100,
	}
	repo := &mockActivityRepository{createActivity: activity}

	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"General","total_tickets":100,"price_cents":150000,"currency":"TWD"}}`, repo)

	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}

	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Tiers) != 1 {
		t.Fatalf("expected 1 tier, got %d", len(resp.Tiers))
	}
	if resp.Tiers[0].PriceCents != 150000 {
		t.Errorf("expected price_cents 150000, got %d", resp.Tiers[0].PriceCents)
	}
	if resp.Tiers[0].Currency != "TWD" {
		t.Errorf("expected currency TWD, got %q", resp.Tiers[0].Currency)
	}
}

func TestCreateActivity_NegativeTierPriceCents(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"General","total_tickets":10,"price_cents":-1}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_InvalidTierCurrency(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"General","total_tickets":10,"currency":"us"}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_MaxTicketsPerUser(t *testing.T) {
	max := 4
	activity := &repository.Activity{
		ID:                1,
		Name:              "Concert",
		MaxTicketsPerUser: &max,
		TotalTickets:      100,
		AvailableTickets:  100,
	}
	repo := &mockActivityRepository{createActivity: activity}

	rr := postCreateActivity(t, `{"name":"Concert","max_tickets_per_user":4,"tier":{"name":"General","total_tickets":100}}`, repo)

	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}

	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.MaxTicketsPerUser == nil || *resp.MaxTicketsPerUser != 4 {
		t.Errorf("expected max_tickets_per_user 4, got %v", resp.MaxTicketsPerUser)
	}
}

func TestCreateActivity_NegativeMaxTicketsPerUser(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","max_tickets_per_user":0,"tier":{"name":"General","total_tickets":10}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_InternalError(t *testing.T) {
	repo := &mockActivityRepository{createErr: errors.New("db error")}
	rr := postCreateActivity(t, `{"name":"Concert","tier":{"name":"General","total_tickets":10}}`, repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestCreateActivity_NameTooLong(t *testing.T) {
	longName := strings.Repeat("a", 256)
	rr := postCreateActivity(t, `{"name":"`+longName+`","tier":{"name":"General","total_tickets":10}}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_RequestBodyTooLarge(t *testing.T) {
	handler := apphttp.NewActivityHandler(&mockActivityRepository{}, noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/activities", strings.NewReader(`{"name":"Concert","tier":{"name":"General","total_tickets":100}}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	req.Body = http.MaxBytesReader(rr, req.Body, 1)
	handler.CreateActivity(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d", rr.Code)
	}
}

// ── GetActivity ───────────────────────────────────────────────────────────────

func TestGetActivity_Success(t *testing.T) {
	activity := &repository.Activity{
		ID:                 42,
		Name:               "Festival",
		TotalTickets:       50,
		ConfirmedTickets:   5,
		ActiveReservations: 3,
		AvailableTickets:   42,
	}
	repo := &mockActivityRepository{getActivity: activity}

	rr := getActivityByID(t, "42", repo)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ID != activity.ID {
		t.Errorf("expected id %d, got %d", activity.ID, resp.ID)
	}
	if resp.AvailableTickets != activity.AvailableTickets {
		t.Errorf("expected available_tickets %d, got %d", activity.AvailableTickets, resp.AvailableTickets)
	}
}

func TestGetActivity_InvalidID(t *testing.T) {
	rr := getActivityByID(t, "abc", &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestGetActivity_ZeroID(t *testing.T) {
	rr := getActivityByID(t, "0", &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestGetActivity_NegativeID(t *testing.T) {
	rr := getActivityByID(t, "-1", &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestGetActivity_NotFound(t *testing.T) {
	repo := &mockActivityRepository{getErr: appErr.ErrActivityNotFound}
	rr := getActivityByID(t, "99", repo)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestGetActivity_InternalError(t *testing.T) {
	repo := &mockActivityRepository{getErr: errors.New("db error")}
	rr := getActivityByID(t, "1", repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── ListActivities ────────────────────────────────────────────────────────────

func listActivities(t *testing.T, query string, repo *mockActivityRepository) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewActivityHandler(repo, noopLogger())
	req := httptest.NewRequest(http.MethodGet, "/activities"+query, nil)
	rr := httptest.NewRecorder()
	handler.ListActivities(rr, req)
	return rr
}

func TestListActivities_Success(t *testing.T) {
	activities := []*repository.Activity{
		{ID: 2, Name: "B", TotalTickets: 50, AvailableTickets: 50},
		{ID: 1, Name: "A", TotalTickets: 100, AvailableTickets: 100},
	}
	repo := &mockActivityRepository{listActivities: activities, listHasMore: false}

	rr := listActivities(t, "", repo)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp apphttp.ListActivitiesResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Activities) != 2 {
		t.Errorf("expected 2 activities, got %d", len(resp.Activities))
	}
	if resp.NextCursor != nil {
		t.Errorf("expected nil next_cursor, got %+v", resp.NextCursor)
	}
}

func TestListActivities_EmptyList(t *testing.T) {
	repo := &mockActivityRepository{listActivities: []*repository.Activity{}, listHasMore: false}

	rr := listActivities(t, "", repo)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp apphttp.ListActivitiesResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Activities) != 0 {
		t.Errorf("expected empty activities, got %d", len(resp.Activities))
	}
	if resp.NextCursor != nil {
		t.Errorf("expected nil next_cursor, got %+v", resp.NextCursor)
	}
}

func TestListActivities_InternalError(t *testing.T) {
	repo := &mockActivityRepository{listErr: errors.New("db error")}
	rr := listActivities(t, "", repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestListActivities_NextCursorPresentWhenHasMore(t *testing.T) {
	activities := []*repository.Activity{
		{ID: 5, Name: "B"},
		{ID: 4, Name: "A"},
	}
	repo := &mockActivityRepository{listActivities: activities, listHasMore: true}

	rr := listActivities(t, "", repo)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var resp apphttp.ListActivitiesResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.NextCursor == nil {
		t.Fatal("expected non-nil next_cursor")
	}
	if resp.NextCursor.AfterID != 4 {
		t.Errorf("expected next_cursor.after_id=4 (last row), got %d", resp.NextCursor.AfterID)
	}
}

func TestListActivities_CursorPassthrough(t *testing.T) {
	repo := &mockActivityRepository{listActivities: []*repository.Activity{}}
	rr := listActivities(t, "?after_id=42&limit=5", repo)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if repo.listCapturedLim != 5 {
		t.Errorf("expected limit=5, got %d", repo.listCapturedLim)
	}
	if repo.listCapturedAfID == nil || *repo.listCapturedAfID != 42 {
		t.Errorf("expected afterID=42, got %v", repo.listCapturedAfID)
	}
}

func TestListActivities_InvalidAfterIDFallsBackToFirstPage(t *testing.T) {
	repo := &mockActivityRepository{listActivities: []*repository.Activity{}}
	rr := listActivities(t, "?after_id=notanumber", repo)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if repo.listCapturedAfID != nil {
		t.Errorf("expected afterID=nil for invalid input, got %v", *repo.listCapturedAfID)
	}
}

// ── UpdateActivity ────────────────────────────────────────────────────────────

func putUpdateActivity(t *testing.T, id string, body string, repo *mockActivityRepository) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewActivityHandler(repo, noopLogger())
	r := chi.NewRouter()
	r.Put("/activities/{id}", handler.UpdateActivity)
	req := httptest.NewRequest(http.MethodPut, "/activities/"+id, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func TestUpdateActivity_Success(t *testing.T) {
	activity := &repository.Activity{
		ID:               1,
		Name:             "Renamed Concert",
		TotalTickets:     200,
		AvailableTickets: 200,
	}
	repo := &mockActivityRepository{updateActivity: activity}

	rr := putUpdateActivity(t, "1", `{"name":"Renamed Concert"}`, repo)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Name != activity.Name {
		t.Errorf("expected name %q, got %q", activity.Name, resp.Name)
	}
}

func TestUpdateActivity_InvalidID(t *testing.T) {
	rr := putUpdateActivity(t, "abc", `{"name":"Concert"}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_ZeroID(t *testing.T) {
	rr := putUpdateActivity(t, "0", `{"name":"Concert"}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_EmptyName(t *testing.T) {
	rr := putUpdateActivity(t, "1", `{"name":""}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_MaxTicketsPerUser(t *testing.T) {
	max := 6
	activity := &repository.Activity{ID: 1, Name: "Concert", MaxTicketsPerUser: &max}
	repo := &mockActivityRepository{updateActivity: activity}

	rr := putUpdateActivity(t, "1", `{"name":"Concert","max_tickets_per_user":6}`, repo)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.MaxTicketsPerUser == nil || *resp.MaxTicketsPerUser != 6 {
		t.Errorf("expected max_tickets_per_user 6, got %v", resp.MaxTicketsPerUser)
	}
}

func TestUpdateActivity_NegativeMaxTicketsPerUser(t *testing.T) {
	rr := putUpdateActivity(t, "1", `{"name":"Concert","max_tickets_per_user":0}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_NotFound(t *testing.T) {
	repo := &mockActivityRepository{updateErr: appErr.ErrActivityNotFound}
	rr := putUpdateActivity(t, "99", `{"name":"Concert"}`, repo)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestUpdateActivity_InternalError(t *testing.T) {
	repo := &mockActivityRepository{updateErr: errors.New("db error")}
	rr := putUpdateActivity(t, "1", `{"name":"Concert"}`, repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── CreateTier ────────────────────────────────────────────────────────────────

func TestCreateTier_Success(t *testing.T) {
	tier := &repository.Tier{ID: 2, ActivityID: 1, Name: "VIP", TotalTickets: 20, AvailableTickets: 20}
	repo := &mockActivityRepository{createTier: tier}

	rr := postCreateTier(t, "1", `{"name":"VIP","total_tickets":20}`, repo)

	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}
	var resp repository.Tier
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Name != "VIP" {
		t.Errorf("expected name VIP, got %q", resp.Name)
	}
	if resp.TotalTickets != 20 {
		t.Errorf("expected total_tickets 20, got %d", resp.TotalTickets)
	}
}

func TestCreateTier_InvalidActivityID(t *testing.T) {
	rr := postCreateTier(t, "abc", `{"name":"VIP","total_tickets":20}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateTier_EmptyName(t *testing.T) {
	rr := postCreateTier(t, "1", `{"name":"","total_tickets":20}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateTier_ZeroTotalTickets(t *testing.T) {
	rr := postCreateTier(t, "1", `{"name":"VIP","total_tickets":0}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateTier_NegativePriceCents(t *testing.T) {
	rr := postCreateTier(t, "1", `{"name":"VIP","total_tickets":20,"price_cents":-1}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateTier_InvalidCurrency(t *testing.T) {
	rr := postCreateTier(t, "1", `{"name":"VIP","total_tickets":20,"currency":"us"}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateTier_InvalidJSON(t *testing.T) {
	rr := postCreateTier(t, "1", `not-json`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

// TestCreateTier_ActivityNotFound proves a tier posted against a
// non-existent activity is rejected, not silently created orphaned.
func TestCreateTier_ActivityNotFound(t *testing.T) {
	repo := &mockActivityRepository{createTierErr: appErr.ErrActivityNotFound}
	rr := postCreateTier(t, "99", `{"name":"VIP","total_tickets":20}`, repo)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestCreateTier_InternalError(t *testing.T) {
	repo := &mockActivityRepository{createTierErr: errors.New("db error")}
	rr := postCreateTier(t, "1", `{"name":"VIP","total_tickets":20}`, repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── UpdateTier ────────────────────────────────────────────────────────────────

func TestUpdateTier_Success(t *testing.T) {
	tier := &repository.Tier{ID: 2, ActivityID: 1, Name: "VIP Gold", PriceCents: 999999, Currency: "USD", TotalTickets: 30}
	repo := &mockActivityRepository{updateTier: tier}

	rr := putUpdateTier(t, "1", "2", `{"name":"VIP Gold","total_tickets":30,"price_cents":999999,"currency":"USD"}`, repo)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
	var resp repository.Tier
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Name != "VIP Gold" {
		t.Errorf("expected name %q, got %q", "VIP Gold", resp.Name)
	}
	if resp.PriceCents != 999999 {
		t.Errorf("expected price_cents 999999, got %d", resp.PriceCents)
	}
}

func TestUpdateTier_InvalidActivityID(t *testing.T) {
	rr := putUpdateTier(t, "abc", "2", `{"name":"VIP","total_tickets":20}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateTier_InvalidTierID(t *testing.T) {
	rr := putUpdateTier(t, "1", "abc", `{"name":"VIP","total_tickets":20}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateTier_EmptyName(t *testing.T) {
	rr := putUpdateTier(t, "1", "2", `{"name":"","total_tickets":20}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateTier_ZeroTotalTickets(t *testing.T) {
	rr := putUpdateTier(t, "1", "2", `{"name":"VIP","total_tickets":0}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

// TestUpdateTier_NotFound covers both "no such tier" and "tier belongs to a
// different activity" — the repository maps both to the same sentinel since
// the caller-visible behavior (and correct HTTP status) is identical.
func TestUpdateTier_NotFound(t *testing.T) {
	repo := &mockActivityRepository{updateTierErr: appErr.ErrTierNotFound}
	rr := putUpdateTier(t, "1", "99", `{"name":"VIP","total_tickets":20}`, repo)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestUpdateTier_CapacityViolation(t *testing.T) {
	repo := &mockActivityRepository{updateTierErr: appErr.ErrTierCapacityViolation}
	rr := putUpdateTier(t, "1", "2", `{"name":"VIP","total_tickets":1}`, repo)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestUpdateTier_InternalError(t *testing.T) {
	repo := &mockActivityRepository{updateTierErr: errors.New("db error")}
	rr := putUpdateTier(t, "1", "2", `{"name":"VIP","total_tickets":20}`, repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}
