package http_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	apphttp "ticket-system/internal/http"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/repository"
)

// ── Helpers ───────────────────────────────────────────────────────────────────

const adminTestSecret = "test-secret-xxxxxxxxxxxxxxxxxxxxxxx"

func makeAdminTestToken(secret, role string, expiry time.Duration) string {
	claims := jwt.MapClaims{
		"user_id": uuid.New().String(),
		"email":   "test@example.com",
		"role":    role,
		"exp":     time.Now().Add(expiry).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		panic("makeAdminTestToken: " + err.Error())
	}
	return signed
}

type mockAdminStatusChecker struct {
	status string
	role   string
}

func (m *mockAdminStatusChecker) GetUserAuthState(_ context.Context, _ uuid.UUID) (string, string, error) {
	return m.status, m.role, nil
}

func buildAdminRouter(
	actRepo *mockActivityRepository,
	userRepo *mockUserProfileRepository,
	checker *mockAdminStatusChecker,
	secret string,
) chi.Router {
	r := chi.NewRouter()
	r.Use(httpmw.RequireAuth(secret))
	r.Use(httpmw.RequireActive(checker))
	r.Use(httpmw.RequireAdmin(checker))

	actH := apphttp.NewActivityHandler(actRepo, noopLogger())
	userH := apphttp.NewUserHandler(userRepo, noopLogger())

	r.Post("/activities", actH.CreateActivity)
	r.Put("/activities/{id}", actH.UpdateActivity)
	r.Get("/admin/users", userH.ListUsers)
	r.Post("/users/{id}/ban", userH.BanUser)
	r.Delete("/users/{id}/ban", userH.UnbanUser)
	return r
}

// ── Tests ─────────────────────────────────────────────────────────────────────

func TestAdminRoutes_Authorization(t *testing.T) {
	userToken := makeAdminTestToken(adminTestSecret, "user", time.Hour)
	adminToken := makeAdminTestToken(adminTestSecret, "admin", time.Hour)
	targetID := uuid.New()

	// Minimal mocks with enough data for the admin smoke-test cases.
	actRepo := &mockActivityRepository{
		createActivity: &repository.Activity{ID: 1, Name: "Test", TotalTickets: 10, AvailableTickets: 10},
		updateActivity: &repository.Activity{ID: 1, Name: "Test", TotalTickets: 10, AvailableTickets: 10},
	}
	userRepo := &mockUserProfileRepository{}

	endpoints := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"CreateActivity", http.MethodPost, "/activities", `{"name":"Test","total_tickets":10}`},
		{"UpdateActivity", http.MethodPut, "/activities/1", `{"name":"Test","total_tickets":10}`},
		{"ListUsers", http.MethodGet, "/admin/users", ""},
		{"BanUser", http.MethodPost, "/users/" + targetID.String() + "/ban", ""},
		{"UnbanUser", http.MethodDelete, "/users/" + targetID.String() + "/ban", ""},
	}

	authCases := []struct {
		scenario    string
		token       string
		status      string
		checkerRole string // the role the DB/cache reports -- what actually decides RequireAdmin now
		wantCode    int    // 0 means "must not be 401 or 403"
	}{
		{"NoToken", "", "active", "", http.StatusUnauthorized},
		{"RegularUser", userToken, "active", "user", http.StatusForbidden},
		{"BannedUser", userToken, "banned", "user", http.StatusForbidden},
		{"Admin", adminToken, "active", "admin", 0},
		// The JWT claims admin (adminToken), but the checker -- standing in
		// for a fresh DB read -- reports the user has since been demoted.
		// This is R-26's core acceptance criterion: RequireAdmin must trust
		// the checker, not the stale claim.
		{"StaleAdminClaim_DemotedInDB", adminToken, "active", "user", http.StatusForbidden},
	}

	for _, ep := range endpoints {
		ep := ep
		t.Run(ep.name, func(t *testing.T) {
			for _, tc := range authCases {
				tc := tc
				t.Run(tc.scenario, func(t *testing.T) {
					checker := &mockAdminStatusChecker{status: tc.status, role: tc.checkerRole}
					r := buildAdminRouter(actRepo, userRepo, checker, adminTestSecret)

					var bodyReader io.Reader
					if ep.body != "" {
						bodyReader = strings.NewReader(ep.body)
					}
					req := httptest.NewRequest(ep.method, ep.path, bodyReader)
					if ep.body != "" {
						req.Header.Set("Content-Type", "application/json")
					}
					if tc.token != "" {
						req.Header.Set("Authorization", "Bearer "+tc.token)
					}

					rr := httptest.NewRecorder()
					r.ServeHTTP(rr, req)

					if tc.wantCode == 0 {
						if rr.Code == http.StatusUnauthorized || rr.Code == http.StatusForbidden {
							t.Errorf("admin should pass middleware, got %d", rr.Code)
						}
					} else if rr.Code != tc.wantCode {
						t.Errorf("expected %d, got %d", tc.wantCode, rr.Code)
					}
				})
			}
		})
	}
}
