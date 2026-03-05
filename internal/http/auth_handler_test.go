package http_test

import (
	"bytes"
	"context"
	"encoding/json"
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
func (m *mockUserRepo) GetUserStatus(_ context.Context, _ uuid.UUID) (string, error) {
	return "active", nil
}

// ── Helpers ───────────────────────────────────────────────────────────────────

const testJWTSecret = "test-secret"

func newAuthHandler(repo *mockUserRepo) *apphttp.AuthHandler {
	return apphttp.NewAuthHandler(repo, testJWTSecret, time.Hour, noopLogger())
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
