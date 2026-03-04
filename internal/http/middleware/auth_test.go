package middleware_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"ticket-system/internal/http/middleware"

	appErr "ticket-system/internal/errors"
)

// ── Helpers ───────────────────────────────────────────────────────────────────

const authTestSecret = "test-secret"

// makeToken creates a signed HS256 JWT for use in tests.
func makeToken(secret string, userID uuid.UUID, role string, expiry time.Duration) string {
	claims := jwt.MapClaims{
		"user_id": userID.String(),
		"email":   "test@example.com",
		"role":    role,
		"exp":     time.Now().Add(expiry).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		panic("makeToken: " + err.Error())
	}
	return signed
}

// okHandler is a simple handler that always returns 200.
var okHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
})

// injectUser returns a request with AuthenticatedUser in its context.
func injectUser(r *http.Request, user middleware.AuthenticatedUser) *http.Request {
	ctx := context.WithValue(r.Context(), middleware.UserContextKey, user)
	return r.WithContext(ctx)
}

// ── Mock UserStatusChecker ────────────────────────────────────────────────────

type mockStatusChecker struct {
	status string
	err    error
}

func (m *mockStatusChecker) GetUserStatus(_ context.Context, _ uuid.UUID) (string, error) {
	return m.status, m.err
}

// ── RequireAuth ───────────────────────────────────────────────────────────────

func TestRequireAuth_ValidToken(t *testing.T) {
	userID := uuid.New()
	token := makeToken(authTestSecret, userID, "user", time.Hour)

	var captured middleware.AuthenticatedUser
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = r.Context().Value(middleware.UserContextKey).(middleware.AuthenticatedUser)
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()

	middleware.RequireAuth(authTestSecret)(next).ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
	if captured.ID != userID {
		t.Errorf("expected user ID %s in context, got %s", userID, captured.ID)
	}
	if captured.Role != "user" {
		t.Errorf("expected role %q, got %q", "user", captured.Role)
	}
}

func TestRequireAuth_MissingHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	middleware.RequireAuth(authTestSecret)(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestRequireAuth_ResponseIsJSON(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	middleware.RequireAuth(authTestSecret)(okHandler).ServeHTTP(rr, req)
	ct := rr.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("expected Content-Type application/json, got %q", ct)
	}
}

func TestRequireAuth_InvalidToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer bad.token.here")
	rr := httptest.NewRecorder()
	middleware.RequireAuth(authTestSecret)(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestRequireAuth_ExpiredToken(t *testing.T) {
	token := makeToken(authTestSecret, uuid.New(), "user", -time.Second)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	middleware.RequireAuth(authTestSecret)(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
	if got := strings.TrimSpace(rr.Body.String()); got != `{"error":"unauthorized"}` {
		t.Errorf("expected body {\"error\":\"unauthorized\"}, got %q", got)
	}
}

// ── RequireAdmin ──────────────────────────────────────────────────────────────

func TestRequireAdmin_AdminAllowed(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = injectUser(req, middleware.AuthenticatedUser{ID: uuid.New(), Email: "admin@example.com", Role: "admin"})
	rr := httptest.NewRecorder()
	middleware.RequireAdmin(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestRequireAdmin_Forbidden(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = injectUser(req, middleware.AuthenticatedUser{ID: uuid.New(), Email: "user@example.com", Role: "user"})
	rr := httptest.NewRecorder()
	middleware.RequireAdmin(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestRequireAdmin_NoContextUser(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	middleware.RequireAdmin(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

// ── RequireActive ─────────────────────────────────────────────────────────────

func TestRequireActive_ActiveUser(t *testing.T) {
	checker := &mockStatusChecker{status: "active"}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = injectUser(req, middleware.AuthenticatedUser{ID: uuid.New(), Email: "user@example.com", Role: "user"})
	rr := httptest.NewRecorder()
	middleware.RequireActive(checker)(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestRequireActive_BannedUser(t *testing.T) {
	checker := &mockStatusChecker{status: "banned"}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = injectUser(req, middleware.AuthenticatedUser{ID: uuid.New(), Email: "banned@example.com", Role: "user"})
	rr := httptest.NewRecorder()
	middleware.RequireActive(checker)(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestRequireActive_UserNotFound(t *testing.T) {
	checker := &mockStatusChecker{err: appErr.ErrUserNotFound}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = injectUser(req, middleware.AuthenticatedUser{ID: uuid.New(), Email: "gone@example.com", Role: "user"})
	rr := httptest.NewRecorder()
	middleware.RequireActive(checker)(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestRequireActive_DBError(t *testing.T) {
	checker := &mockStatusChecker{err: errors.New("db down")}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = injectUser(req, middleware.AuthenticatedUser{ID: uuid.New(), Email: "user@example.com", Role: "user"})
	rr := httptest.NewRecorder()
	middleware.RequireActive(checker)(okHandler).ServeHTTP(rr, req)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}
