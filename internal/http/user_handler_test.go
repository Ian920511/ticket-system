package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	apphttp "ticket-system/internal/http"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/repository"
)

// ── Mock userProfileRepository ────────────────────────────────────────────────

type mockUserProfileRepository struct {
	getUserByID            func(ctx context.Context, id uuid.UUID) (*repository.User, error)
	updateUserStatus       func(ctx context.Context, id uuid.UUID, status string) error
	banUserAndRevokeTokens func(ctx context.Context, id uuid.UUID) error
	updateUserRole         func(ctx context.Context, id uuid.UUID, newRole string) error
	listUsers              func(ctx context.Context, limit, offset int) ([]*repository.User, int, error)
	getActiveReservations  func(ctx context.Context, userID uuid.UUID) ([]repository.UserReservation, error)
	getUserOrders          func(ctx context.Context, userID uuid.UUID) ([]repository.UserOrder, error)
}

func (m *mockUserProfileRepository) GetUserByID(ctx context.Context, id uuid.UUID) (*repository.User, error) {
	if m.getUserByID != nil {
		return m.getUserByID(ctx, id)
	}
	return &repository.User{ID: id, Email: "user@example.com", Role: "user", Status: "active"}, nil
}

func (m *mockUserProfileRepository) UpdateUserStatus(ctx context.Context, id uuid.UUID, status string) error {
	if m.updateUserStatus != nil {
		return m.updateUserStatus(ctx, id, status)
	}
	return nil
}

func (m *mockUserProfileRepository) BanUserAndRevokeTokens(ctx context.Context, id uuid.UUID) error {
	if m.banUserAndRevokeTokens != nil {
		return m.banUserAndRevokeTokens(ctx, id)
	}
	return nil
}

func (m *mockUserProfileRepository) UpdateUserRole(ctx context.Context, id uuid.UUID, newRole string) error {
	if m.updateUserRole != nil {
		return m.updateUserRole(ctx, id, newRole)
	}
	return nil
}

func (m *mockUserProfileRepository) ListUsers(ctx context.Context, limit, offset int) ([]*repository.User, int, error) {
	if m.listUsers != nil {
		return m.listUsers(ctx, limit, offset)
	}
	return []*repository.User{}, 0, nil
}

func (m *mockUserProfileRepository) GetActiveReservations(ctx context.Context, userID uuid.UUID) ([]repository.UserReservation, error) {
	if m.getActiveReservations != nil {
		return m.getActiveReservations(ctx, userID)
	}
	return []repository.UserReservation{}, nil
}

func (m *mockUserProfileRepository) GetUserOrders(ctx context.Context, userID uuid.UUID) ([]repository.UserOrder, error) {
	if m.getUserOrders != nil {
		return m.getUserOrders(ctx, userID)
	}
	return []repository.UserOrder{}, nil
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func newUserHandler(repo *mockUserProfileRepository) *apphttp.UserHandler {
	return apphttp.NewUserHandler(repo, noopLogger())
}

func withChiID(r *http.Request, id string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// ── ListUsers ─────────────────────────────────────────────────────────────────

func TestUserHandler_ListUsers_Success(t *testing.T) {
	now := time.Now()
	users := []*repository.User{
		{ID: uuid.New(), Email: "a@example.com", Role: "user", Status: "active", CreatedAt: now},
		{ID: uuid.New(), Email: "b@example.com", Role: "admin", Status: "active", CreatedAt: now},
	}
	repo := &mockUserProfileRepository{
		listUsers: func(_ context.Context, _, _ int) ([]*repository.User, int, error) {
			return users, 2, nil
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	rr := httptest.NewRecorder()
	newUserHandler(repo).ListUsers(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp struct {
		Total int                      `json:"total"`
		Users []map[string]interface{} `json:"users"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Total != 2 {
		t.Errorf("expected total 2, got %d", resp.Total)
	}
	if len(resp.Users) != 2 {
		t.Errorf("expected 2 users, got %d", len(resp.Users))
	}
}

func TestUserHandler_ListUsers_EmptyList(t *testing.T) {
	repo := &mockUserProfileRepository{
		listUsers: func(_ context.Context, _, _ int) ([]*repository.User, int, error) {
			return []*repository.User{}, 0, nil
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	rr := httptest.NewRecorder()
	newUserHandler(repo).ListUsers(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp struct {
		Total int `json:"total"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Total != 0 {
		t.Errorf("expected total 0, got %d", resp.Total)
	}
}

func TestUserHandler_ListUsers_InternalError(t *testing.T) {
	repo := &mockUserProfileRepository{
		listUsers: func(_ context.Context, _, _ int) ([]*repository.User, int, error) {
			return nil, 0, errors.New("db error")
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	rr := httptest.NewRecorder()
	newUserHandler(repo).ListUsers(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── BanUser ───────────────────────────────────────────────────────────────────

func TestUserHandler_BanUser_Success(t *testing.T) {
	targetID := uuid.New()
	var bannedID uuid.UUID

	repo := &mockUserProfileRepository{
		banUserAndRevokeTokens: func(_ context.Context, id uuid.UUID) error {
			bannedID = id
			return nil
		},
	}

	req := httptest.NewRequest(http.MethodPost, "/users/"+targetID.String()+"/ban", nil)
	req = withChiID(req, targetID.String())
	rr := httptest.NewRecorder()
	newUserHandler(repo).BanUser(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
	if bannedID != targetID {
		t.Errorf("expected ban call with id %v, got %v", targetID, bannedID)
	}
}

func TestUserHandler_BanUser_InvalidID(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/users/not-a-uuid/ban", nil)
	req = withChiID(req, "not-a-uuid")
	rr := httptest.NewRecorder()
	newUserHandler(&mockUserProfileRepository{}).BanUser(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUserHandler_BanUser_SelfBan(t *testing.T) {
	adminID := uuid.New()

	req := httptest.NewRequest(http.MethodPost, "/users/"+adminID.String()+"/ban", nil)
	req = withChiID(req, adminID.String())
	ctx := context.WithValue(req.Context(), httpmw.UserContextKey,
		httpmw.AuthenticatedUser{ID: adminID, Email: "admin@example.com", Role: "admin"})
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	newUserHandler(&mockUserProfileRepository{}).BanUser(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestUserHandler_BanUser_NotFound(t *testing.T) {
	repo := &mockUserProfileRepository{
		banUserAndRevokeTokens: func(_ context.Context, _ uuid.UUID) error {
			return appErr.ErrUserNotFound
		},
	}

	id := uuid.New()
	req := httptest.NewRequest(http.MethodPost, "/users/"+id.String()+"/ban", nil)
	req = withChiID(req, id.String())
	rr := httptest.NewRecorder()
	newUserHandler(repo).BanUser(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestUserHandler_BanUser_InternalError(t *testing.T) {
	repo := &mockUserProfileRepository{
		banUserAndRevokeTokens: func(_ context.Context, _ uuid.UUID) error {
			return errors.New("db error")
		},
	}

	id := uuid.New()
	req := httptest.NewRequest(http.MethodPost, "/users/"+id.String()+"/ban", nil)
	req = withChiID(req, id.String())
	rr := httptest.NewRecorder()
	newUserHandler(repo).BanUser(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── UnbanUser ─────────────────────────────────────────────────────────────────

func TestUserHandler_UnbanUser_Success(t *testing.T) {
	targetID := uuid.New()
	var unbannedID uuid.UUID

	repo := &mockUserProfileRepository{
		updateUserStatus: func(_ context.Context, id uuid.UUID, status string) error {
			unbannedID = id
			return nil
		},
	}

	req := httptest.NewRequest(http.MethodDelete, "/users/"+targetID.String()+"/ban", nil)
	req = withChiID(req, targetID.String())
	rr := httptest.NewRecorder()
	newUserHandler(repo).UnbanUser(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
	if unbannedID != targetID {
		t.Errorf("expected unban call with id %v, got %v", targetID, unbannedID)
	}
}

func TestUserHandler_UnbanUser_InvalidID(t *testing.T) {
	req := httptest.NewRequest(http.MethodDelete, "/users/bad-id/ban", nil)
	req = withChiID(req, "bad-id")
	rr := httptest.NewRecorder()
	newUserHandler(&mockUserProfileRepository{}).UnbanUser(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUserHandler_UnbanUser_NotFound(t *testing.T) {
	repo := &mockUserProfileRepository{
		updateUserStatus: func(_ context.Context, _ uuid.UUID, _ string) error {
			return appErr.ErrUserNotFound
		},
	}

	id := uuid.New()
	req := httptest.NewRequest(http.MethodDelete, "/users/"+id.String()+"/ban", nil)
	req = withChiID(req, id.String())
	rr := httptest.NewRecorder()
	newUserHandler(repo).UnbanUser(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

// ── UpdateUserRole ────────────────────────────────────────────────────────────

func postUpdateUserRole(repo *mockUserProfileRepository, targetID uuid.UUID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/users/"+targetID.String()+"/role", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = withChiID(req, targetID.String())
	rr := httptest.NewRecorder()
	newUserHandler(repo).UpdateUserRole(rr, req)
	return rr
}

func TestUserHandler_UpdateUserRole_Success(t *testing.T) {
	targetID := uuid.New()
	var gotID uuid.UUID
	var gotRole string

	repo := &mockUserProfileRepository{
		updateUserRole: func(_ context.Context, id uuid.UUID, newRole string) error {
			gotID, gotRole = id, newRole
			return nil
		},
	}

	rr := postUpdateUserRole(repo, targetID, `{"role":"admin"}`)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
	if gotID != targetID {
		t.Errorf("expected update call with id %v, got %v", targetID, gotID)
	}
	if gotRole != "admin" {
		t.Errorf("expected role %q, got %q", "admin", gotRole)
	}
}

func TestUserHandler_UpdateUserRole_InvalidID(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/users/not-a-uuid/role", strings.NewReader(`{"role":"admin"}`))
	req.Header.Set("Content-Type", "application/json")
	req = withChiID(req, "not-a-uuid")
	rr := httptest.NewRecorder()
	newUserHandler(&mockUserProfileRepository{}).UpdateUserRole(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUserHandler_UpdateUserRole_InvalidRole(t *testing.T) {
	rr := postUpdateUserRole(&mockUserProfileRepository{}, uuid.New(), `{"role":"superadmin"}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUserHandler_UpdateUserRole_InvalidJSON(t *testing.T) {
	rr := postUpdateUserRole(&mockUserProfileRepository{}, uuid.New(), `not-json`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUserHandler_UpdateUserRole_SelfChange(t *testing.T) {
	adminID := uuid.New()

	req := httptest.NewRequest(http.MethodPost, "/users/"+adminID.String()+"/role", strings.NewReader(`{"role":"user"}`))
	req.Header.Set("Content-Type", "application/json")
	req = withChiID(req, adminID.String())
	ctx := context.WithValue(req.Context(), httpmw.UserContextKey,
		httpmw.AuthenticatedUser{ID: adminID, Email: "admin@example.com", Role: "admin"})
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	newUserHandler(&mockUserProfileRepository{}).UpdateUserRole(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestUserHandler_UpdateUserRole_NotFound(t *testing.T) {
	repo := &mockUserProfileRepository{
		updateUserRole: func(_ context.Context, _ uuid.UUID, _ string) error {
			return appErr.ErrUserNotFound
		},
	}
	rr := postUpdateUserRole(repo, uuid.New(), `{"role":"admin"}`)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestUserHandler_UpdateUserRole_InternalError(t *testing.T) {
	repo := &mockUserProfileRepository{
		updateUserRole: func(_ context.Context, _ uuid.UUID, _ string) error {
			return errors.New("db error")
		},
	}
	rr := postUpdateUserRole(repo, uuid.New(), `{"role":"admin"}`)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── GetMe ─────────────────────────────────────────────────────────────────────

func TestUserHandler_GetMe_NoAuthContext(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	rr := httptest.NewRecorder()
	newUserHandler(&mockUserProfileRepository{}).GetMe(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestUserHandler_GetMe_Success(t *testing.T) {
	userID := uuid.New()
	now := time.Now()
	resID := uuid.New()

	repo := &mockUserProfileRepository{
		getActiveReservations: func(_ context.Context, _ uuid.UUID) ([]repository.UserReservation, error) {
			return []repository.UserReservation{
				{ID: resID, ActivityID: 42, ExpiresAt: now.Add(time.Hour), CreatedAt: now},
			}, nil
		},
		getUserOrders: func(_ context.Context, _ uuid.UUID) ([]repository.UserOrder, error) {
			return []repository.UserOrder{
				{ID: 7, ActivityID: 42, CreatedAt: now},
			}, nil
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	ctx := context.WithValue(req.Context(), httpmw.UserContextKey,
		httpmw.AuthenticatedUser{ID: userID, Email: "me@example.com", Role: "user"})
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	newUserHandler(repo).GetMe(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var resp struct {
		ID           string                   `json:"id"`
		Email        string                   `json:"email"`
		Role         string                   `json:"role"`
		Reservations []map[string]interface{} `json:"reservations"`
		Orders       []map[string]interface{} `json:"orders"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.ID != userID.String() {
		t.Errorf("expected id %s, got %s", userID, resp.ID)
	}
	if resp.Email != "me@example.com" {
		t.Errorf("expected email me@example.com, got %s", resp.Email)
	}
	if len(resp.Reservations) != 1 {
		t.Errorf("expected 1 reservation, got %d", len(resp.Reservations))
	}
	if len(resp.Orders) != 1 {
		t.Errorf("expected 1 order, got %d", len(resp.Orders))
	}
}

func TestUserHandler_GetMe_ReservationsError(t *testing.T) {
	repo := &mockUserProfileRepository{
		getActiveReservations: func(_ context.Context, _ uuid.UUID) ([]repository.UserReservation, error) {
			return nil, errors.New("db error")
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	ctx := context.WithValue(req.Context(), httpmw.UserContextKey,
		httpmw.AuthenticatedUser{ID: uuid.New(), Email: "me@example.com", Role: "user"})
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	newUserHandler(repo).GetMe(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestUserHandler_GetMe_OrdersError(t *testing.T) {
	repo := &mockUserProfileRepository{
		getUserOrders: func(_ context.Context, _ uuid.UUID) ([]repository.UserOrder, error) {
			return nil, errors.New("db error")
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	ctx := context.WithValue(req.Context(), httpmw.UserContextKey,
		httpmw.AuthenticatedUser{ID: uuid.New(), Email: "me@example.com", Role: "user"})
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	newUserHandler(repo).GetMe(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}
