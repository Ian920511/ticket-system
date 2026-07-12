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
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	appErr "ticket-system/internal/errors"
	apphttp "ticket-system/internal/http"
	"ticket-system/internal/repository"
)

// ── Mock userRepository ───────────────────────────────────────────────────────

type mockUserRepo struct {
	createUser     func(ctx context.Context, email, password, role string) (*repository.User, error)
	getUserByEmail func(ctx context.Context, email string) (*repository.User, error)
}

func (m *mockUserRepo) CreateUser(ctx context.Context, email, password, role string) (*repository.User, error) {
	if m.createUser != nil {
		return m.createUser(ctx, email, password, role)
	}
	return &repository.User{ID: uuid.New(), Email: email, Role: role, Status: "active"}, nil
}

func (m *mockUserRepo) GetUserByEmail(ctx context.Context, email string) (*repository.User, error) {
	if m.getUserByEmail != nil {
		return m.getUserByEmail(ctx, email)
	}
	return nil, appErr.ErrUserNotFound
}

func (m *mockUserRepo) GetUserByID(_ context.Context, _ uuid.UUID) (*repository.User, error) {
	return nil, nil
}
func (m *mockUserRepo) UpdateUserStatus(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}
func (m *mockUserRepo) ListUsers(_ context.Context, _, _ int) ([]*repository.User, int, error) {
	return nil, 0, nil
}

// ── Mock refreshTokenRepository ───────────────────────────────────────────────

type mockRefreshTokenRepo struct {
	create      func(ctx context.Context, userID uuid.UUID, ttl time.Duration) (string, error)
	rotateToken func(ctx context.Context, rawToken string, newTTL time.Duration) (repository.RotationResult, error)
	revokeOne   func(ctx context.Context, rawToken string) error
}

func (m *mockRefreshTokenRepo) Create(ctx context.Context, userID uuid.UUID, ttl time.Duration) (string, error) {
	if m.create != nil {
		return m.create(ctx, userID, ttl)
	}
	return "mock-refresh-token", nil
}

func (m *mockRefreshTokenRepo) RotateToken(ctx context.Context, rawToken string, newTTL time.Duration) (repository.RotationResult, error) {
	if m.rotateToken != nil {
		return m.rotateToken(ctx, rawToken, newTTL)
	}
	return repository.RotationResult{}, appErr.ErrRefreshTokenInvalid
}

func (m *mockRefreshTokenRepo) RevokeOne(ctx context.Context, rawToken string) error {
	if m.revokeOne != nil {
		return m.revokeOne(ctx, rawToken)
	}
	return nil
}

// ── Helpers ───────────────────────────────────────────────────────────────────

const testJWTSecret = "test-secret"
const testRefreshTTL = 7 * 24 * time.Hour

func newAuthHandler(repo *mockUserRepo) *apphttp.AuthHandler {
	return newAuthHandlerWithTokens(repo, &mockRefreshTokenRepo{})
}

func newAuthHandlerWithTokens(repo *mockUserRepo, tokenRepo *mockRefreshTokenRepo) *apphttp.AuthHandler {
	return apphttp.NewAuthHandler(repo, tokenRepo, testJWTSecret, time.Hour, testRefreshTTL, noopLogger())
}

func postRegister(t *testing.T, body string, repo *mockUserRepo) *httptest.ResponseRecorder {
	t.Helper()
	h := newAuthHandler(repo)
	req := httptest.NewRequest(http.MethodPost, "/register", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Register(rr, req)
	return rr
}

func postLogin(t *testing.T, body string, repo *mockUserRepo) *httptest.ResponseRecorder {
	t.Helper()
	h := newAuthHandler(repo)
	req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Login(rr, req)
	return rr
}

func postRefresh(h *apphttp.AuthHandler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/refresh", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Refresh(rr, req)
	return rr
}

func postLogout(h *apphttp.AuthHandler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/logout", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Logout(rr, req)
	return rr
}

// bcryptHash returns a bcrypt hash of the given plaintext password.
func bcryptHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt hash failed: %v", err)
	}
	return string(hash)
}

// ── Register ──────────────────────────────────────────────────────────────────

func TestRegister_Success(t *testing.T) {
	rr := postRegister(t, `{"email":"user@example.com","password":"secret123"}`, &mockUserRepo{})
	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}
	// body should be empty JSON object
	var body map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body) != 0 {
		t.Errorf("expected empty JSON object, got %v", body)
	}
}

func TestRegister_InvalidJSON(t *testing.T) {
	rr := postRegister(t, `not-json`, &mockUserRepo{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestRegister_EmptyEmail(t *testing.T) {
	rr := postRegister(t, `{"email":"","password":"secret123"}`, &mockUserRepo{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestRegister_InvalidEmail(t *testing.T) {
	rr := postRegister(t, `{"email":"nodomain","password":"secret123"}`, &mockUserRepo{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestRegister_ShortPassword(t *testing.T) {
	rr := postRegister(t, `{"email":"user@example.com","password":"1234567"}`, &mockUserRepo{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestRegister_EmailTooLong(t *testing.T) {
	// 256-character local part → email exceeds 255 chars after parsing
	long := strings.Repeat("a", 256) + "@example.com"
	body, _ := json.Marshal(map[string]string{"email": long, "password": "secret123!"})
	rr := postRegister(t, string(body), &mockUserRepo{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestRegister_PasswordTooLong(t *testing.T) {
	// 73-byte password exceeds bcrypt limit of 72 bytes
	long := strings.Repeat("a", 73)
	body, _ := json.Marshal(map[string]string{"email": "user@example.com", "password": long})
	rr := postRegister(t, string(body), &mockUserRepo{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestRegister_EmailTaken(t *testing.T) {
	repo := &mockUserRepo{
		createUser: func(_ context.Context, _, _, _ string) (*repository.User, error) {
			return nil, appErr.ErrEmailTaken
		},
	}
	rr := postRegister(t, `{"email":"taken@example.com","password":"secret123"}`, repo)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d", rr.Code)
	}
}

func TestRegister_AlwaysAssignsUserRole(t *testing.T) {
	var receivedRole string
	repo := &mockUserRepo{
		createUser: func(_ context.Context, _, _, role string) (*repository.User, error) {
			receivedRole = role
			return &repository.User{ID: uuid.New(), Email: "u@e.com", Role: role, Status: "active"}, nil
		},
	}
	// Role field is not accepted in the request body; system always assigns "user".
	rr := postRegister(t, `{"email":"u@e.com","password":"secret123"}`, repo)
	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}
	if receivedRole != "user" {
		t.Errorf("expected role %q, got %q", "user", receivedRole)
	}
}

func TestRegister_RequestBodyTooLarge(t *testing.T) {
	h := newAuthHandler(&mockUserRepo{})
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(`{"email":"user@example.com","password":"secret123"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	req.Body = http.MaxBytesReader(rr, req.Body, 1)
	h.Register(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d", rr.Code)
	}
}

// ── Login ─────────────────────────────────────────────────────────────────────

func TestLogin_Success(t *testing.T) {
	const password = "secret123"
	hash := bcryptHash(t, password)
	repo := &mockUserRepo{
		getUserByEmail: func(_ context.Context, _ string) (*repository.User, error) {
			return &repository.User{
				ID:       uuid.New(),
				Email:    "user@example.com",
				Password: hash,
				Role:     "user",
				Status:   "active",
			}, nil
		},
	}
	rr := postLogin(t, `{"email":"user@example.com","password":"secret123"}`, repo)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["token"] == "" {
		t.Error("expected non-empty token in response")
	}
	if resp["access_token"] == "" {
		t.Error("expected non-empty access_token in response")
	}
	if resp["access_token"] != resp["token"] {
		t.Errorf("expected access_token to equal the deprecated token alias, got %q vs %q", resp["access_token"], resp["token"])
	}
	if resp["refresh_token"] == "" {
		t.Error("expected non-empty refresh_token in response")
	}
}

func TestLogin_RefreshTokenCreateFails(t *testing.T) {
	hash := bcryptHash(t, "secret123")
	userRepo := &mockUserRepo{
		getUserByEmail: func(_ context.Context, _ string) (*repository.User, error) {
			return &repository.User{ID: uuid.New(), Email: "user@example.com", Password: hash, Role: "user", Status: "active"}, nil
		},
	}
	tokenRepo := &mockRefreshTokenRepo{
		create: func(_ context.Context, _ uuid.UUID, _ time.Duration) (string, error) {
			return "", errors.New("db down")
		},
	}
	h := newAuthHandlerWithTokens(userRepo, tokenRepo)
	req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewBufferString(`{"email":"user@example.com","password":"secret123"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Login(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestLogin_InvalidJSON(t *testing.T) {
	rr := postLogin(t, `not-json`, &mockUserRepo{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestLogin_UserNotFound(t *testing.T) {
	repo := &mockUserRepo{
		getUserByEmail: func(_ context.Context, _ string) (*repository.User, error) {
			return nil, appErr.ErrUserNotFound
		},
	}
	rr := postLogin(t, `{"email":"nobody@example.com","password":"secret123"}`, repo)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestLogin_WrongPassword(t *testing.T) {
	hash := bcryptHash(t, "rightpassword")
	repo := &mockUserRepo{
		getUserByEmail: func(_ context.Context, _ string) (*repository.User, error) {
			return &repository.User{
				ID:       uuid.New(),
				Email:    "user@example.com",
				Password: hash,
				Role:     "user",
				Status:   "active",
			}, nil
		},
	}
	rr := postLogin(t, `{"email":"user@example.com","password":"wrongpassword"}`, repo)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

// TestLogin_BannedUser: a banned user with the correct password must not be
// issued a token pair. Checked after bcrypt so a wrong password still reads
// as plain 401 and can't probe account status.
func TestLogin_BannedUser(t *testing.T) {
	const password = "secret123"
	hash := bcryptHash(t, password)
	repo := &mockUserRepo{
		getUserByEmail: func(_ context.Context, _ string) (*repository.User, error) {
			return &repository.User{
				ID:       uuid.New(),
				Email:    "banned@example.com",
				Password: hash,
				Role:     "user",
				Status:   "banned",
			}, nil
		},
	}
	rr := postLogin(t, `{"email":"banned@example.com","password":"secret123"}`, repo)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

// ── Refresh ───────────────────────────────────────────────────────────────────

func TestRefresh_Success(t *testing.T) {
	userID := uuid.New()
	tokenRepo := &mockRefreshTokenRepo{
		rotateToken: func(_ context.Context, rawToken string, _ time.Duration) (repository.RotationResult, error) {
			if rawToken != "valid-refresh-token" {
				t.Errorf("expected raw token %q, got %q", "valid-refresh-token", rawToken)
			}
			return repository.RotationResult{
				RawToken: "new-refresh-token",
				UserID:   userID,
				Email:    "user@example.com",
				Role:     "user",
			}, nil
		},
	}
	h := newAuthHandlerWithTokens(&mockUserRepo{}, tokenRepo)

	rr := postRefresh(h, `{"refresh_token":"valid-refresh-token"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}

	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["access_token"] == "" {
		t.Error("expected non-empty access_token in response")
	}
	if resp["refresh_token"] != "new-refresh-token" {
		t.Errorf("expected refresh_token %q, got %q", "new-refresh-token", resp["refresh_token"])
	}
}

func TestRefresh_InvalidJSON(t *testing.T) {
	h := newAuthHandler(&mockUserRepo{})
	rr := postRefresh(h, `not-json`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestRefresh_EmptyToken(t *testing.T) {
	h := newAuthHandler(&mockUserRepo{})
	rr := postRefresh(h, `{"refresh_token":""}`)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

// TestRefresh_UniformRejection proves the "never let a client distinguish
// why" contract: invalid, reused, and banned all map to the identical 401.
func TestRefresh_UniformRejection(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"Invalid", appErr.ErrRefreshTokenInvalid},
		{"Reused", appErr.ErrRefreshTokenReused},
		{"Banned", appErr.ErrUserBanned},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tokenRepo := &mockRefreshTokenRepo{
				rotateToken: func(_ context.Context, _ string, _ time.Duration) (repository.RotationResult, error) {
					return repository.RotationResult{}, tc.err
				},
			}
			h := newAuthHandlerWithTokens(&mockUserRepo{}, tokenRepo)
			rr := postRefresh(h, `{"refresh_token":"some-token"}`)
			if rr.Code != http.StatusUnauthorized {
				t.Errorf("expected 401, got %d", rr.Code)
			}
		})
	}
}

func TestRefresh_UnexpectedError(t *testing.T) {
	tokenRepo := &mockRefreshTokenRepo{
		rotateToken: func(_ context.Context, _ string, _ time.Duration) (repository.RotationResult, error) {
			return repository.RotationResult{}, errors.New("db down")
		},
	}
	h := newAuthHandlerWithTokens(&mockUserRepo{}, tokenRepo)
	rr := postRefresh(h, `{"refresh_token":"some-token"}`)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

// ── Logout ────────────────────────────────────────────────────────────────────

func TestLogout_Success(t *testing.T) {
	var revoked string
	tokenRepo := &mockRefreshTokenRepo{
		revokeOne: func(_ context.Context, rawToken string) error {
			revoked = rawToken
			return nil
		},
	}
	h := newAuthHandlerWithTokens(&mockUserRepo{}, tokenRepo)

	rr := postLogout(h, `{"refresh_token":"some-token"}`)
	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
	if revoked != "some-token" {
		t.Errorf("expected RevokeOne called with %q, got %q", "some-token", revoked)
	}
}

func TestLogout_AlreadyDeadToken_StillNoContent(t *testing.T) {
	// RevokeOne's own contract treats revoking an already-dead or unknown
	// token as a no-op, not an error -- Logout must not leak that distinction.
	h := newAuthHandlerWithTokens(&mockUserRepo{}, &mockRefreshTokenRepo{})
	rr := postLogout(h, `{"refresh_token":"never-issued"}`)
	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
}

func TestLogout_EmptyToken(t *testing.T) {
	h := newAuthHandler(&mockUserRepo{})
	rr := postLogout(h, `{"refresh_token":""}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestLogout_InvalidJSON(t *testing.T) {
	h := newAuthHandler(&mockUserRepo{})
	rr := postLogout(h, `not-json`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestLogout_RevokeFails(t *testing.T) {
	tokenRepo := &mockRefreshTokenRepo{
		revokeOne: func(_ context.Context, _ string) error {
			return errors.New("db down")
		},
	}
	h := newAuthHandlerWithTokens(&mockUserRepo{}, tokenRepo)
	rr := postLogout(h, `{"refresh_token":"some-token"}`)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}
