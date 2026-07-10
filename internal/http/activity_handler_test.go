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
}

func (m *mockActivityRepository) CreateActivity(_ context.Context, _ string, _ int, _ int64, _ string) (*repository.Activity, error) {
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

func (m *mockActivityRepository) UpdateActivity(_ context.Context, _ int64, _ string, _ int, _ int64, _ string) (*repository.Activity, error) {
	return m.updateActivity, m.updateErr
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

// ── CreateActivity ────────────────────────────────────────────────────────────

func TestCreateActivity_Success(t *testing.T) {
	activity := &repository.Activity{
		ID:               1,
		Name:             "Concert",
		TotalTickets:     100,
		AvailableTickets: 100,
	}
	repo := &mockActivityRepository{createActivity: activity}

	rr := postCreateActivity(t, `{"name":"Concert","total_tickets":100}`, repo)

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
	rr := postCreateActivity(t, `{"name":"","total_tickets":10}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_ZeroTotalTickets(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","total_tickets":0}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_NegativeTotalTickets(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","total_tickets":-1}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_WithPrice(t *testing.T) {
	activity := &repository.Activity{
		ID:               1,
		Name:             "Concert",
		PriceCents:       150000,
		Currency:         "TWD",
		TotalTickets:     100,
		AvailableTickets: 100,
	}
	repo := &mockActivityRepository{createActivity: activity}

	rr := postCreateActivity(t, `{"name":"Concert","total_tickets":100,"price_cents":150000,"currency":"TWD"}`, repo)

	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}

	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.PriceCents != 150000 {
		t.Errorf("expected price_cents 150000, got %d", resp.PriceCents)
	}
	if resp.Currency != "TWD" {
		t.Errorf("expected currency TWD, got %q", resp.Currency)
	}
}

func TestCreateActivity_NegativePriceCents(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","total_tickets":10,"price_cents":-1}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_InvalidCurrency(t *testing.T) {
	rr := postCreateActivity(t, `{"name":"Concert","total_tickets":10,"currency":"us"}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_InternalError(t *testing.T) {
	repo := &mockActivityRepository{createErr: errors.New("db error")}
	rr := postCreateActivity(t, `{"name":"Concert","total_tickets":10}`, repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestCreateActivity_NameTooLong(t *testing.T) {
	longName := strings.Repeat("a", 256)
	rr := postCreateActivity(t, `{"name":"`+longName+`","total_tickets":10}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestCreateActivity_RequestBodyTooLarge(t *testing.T) {
	handler := apphttp.NewActivityHandler(&mockActivityRepository{}, noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/activities", strings.NewReader(`{"name":"Concert","total_tickets":100}`))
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
		Name:             "Updated Concert",
		TotalTickets:     200,
		AvailableTickets: 200,
	}
	repo := &mockActivityRepository{updateActivity: activity}

	rr := putUpdateActivity(t, "1", `{"name":"Updated Concert","total_tickets":200}`, repo)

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
	if resp.TotalTickets != activity.TotalTickets {
		t.Errorf("expected total_tickets %d, got %d", activity.TotalTickets, resp.TotalTickets)
	}
}

func TestUpdateActivity_InvalidID(t *testing.T) {
	rr := putUpdateActivity(t, "abc", `{"name":"Concert","total_tickets":100}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_ZeroID(t *testing.T) {
	rr := putUpdateActivity(t, "0", `{"name":"Concert","total_tickets":100}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_EmptyName(t *testing.T) {
	rr := putUpdateActivity(t, "1", `{"name":"","total_tickets":100}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_ZeroTotalTickets(t *testing.T) {
	rr := putUpdateActivity(t, "1", `{"name":"Concert","total_tickets":0}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_WithPrice(t *testing.T) {
	activity := &repository.Activity{
		ID:               1,
		Name:             "Updated Concert",
		PriceCents:       999999,
		Currency:         "USD",
		TotalTickets:     200,
		AvailableTickets: 200,
	}
	repo := &mockActivityRepository{updateActivity: activity}

	rr := putUpdateActivity(t, "1", `{"name":"Updated Concert","total_tickets":200,"price_cents":999999,"currency":"USD"}`, repo)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp repository.Activity
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.PriceCents != 999999 {
		t.Errorf("expected price_cents 999999, got %d", resp.PriceCents)
	}
	if resp.Currency != "USD" {
		t.Errorf("expected currency USD, got %q", resp.Currency)
	}
}

func TestUpdateActivity_NegativePriceCents(t *testing.T) {
	rr := putUpdateActivity(t, "1", `{"name":"Concert","total_tickets":100,"price_cents":-1}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_InvalidCurrency(t *testing.T) {
	rr := putUpdateActivity(t, "1", `{"name":"Concert","total_tickets":100,"currency":"toolong"}`, &mockActivityRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpdateActivity_NotFound(t *testing.T) {
	repo := &mockActivityRepository{updateErr: appErr.ErrActivityNotFound}
	rr := putUpdateActivity(t, "99", `{"name":"Concert","total_tickets":100}`, repo)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestUpdateActivity_CapacityViolation(t *testing.T) {
	repo := &mockActivityRepository{updateErr: appErr.ErrActivityCapacityViolation}
	rr := putUpdateActivity(t, "1", `{"name":"Concert","total_tickets":1}`, repo)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestUpdateActivity_InternalError(t *testing.T) {
	repo := &mockActivityRepository{updateErr: errors.New("db error")}
	rr := putUpdateActivity(t, "1", `{"name":"Concert","total_tickets":100}`, repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}
