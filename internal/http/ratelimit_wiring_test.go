package http_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	apphttp "ticket-system/internal/http"
	httpmw "ticket-system/internal/http/middleware"
)

// newRLMiddleware creates a RedisRateLimiter backed by miniredis for wiring tests.
func newRLMiddleware(t *testing.T, limit int) func(http.Handler) http.Handler {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	return httpmw.NewRedisRateLimiter(rdb, limit, time.Minute, false).Middleware()
}

// authInjectMW is a middleware that injects a fake AuthenticatedUser into the context,
// bypassing RequireAuth/RequireActive for handler-level wiring tests.
func authInjectMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := httpmw.AuthenticatedUser{ID: uuid.New(), Email: "test@example.com", Role: "user"}
		ctx := context.WithValue(r.Context(), httpmw.UserContextKey, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func TestRateLimitWiring_CreateReservation(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)

	handler := apphttp.NewReservationHandler(&mockReservationService{}, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/reservations", handler.CreateReservation)

	send := func() int {
		req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(`{"activity_id":1}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "1.2.3.4:9000"
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr.Code
	}

	for i := 0; i < limit; i++ {
		if code := send(); code == http.StatusTooManyRequests {
			t.Fatalf("request %d: got 429 before limit reached", i+1)
		}
	}
	if code := send(); code != http.StatusTooManyRequests {
		t.Errorf("expected 429 after limit, got %d", code)
	}
}

func TestRateLimitWiring_GetMe(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)

	handler := apphttp.NewUserHandler(&mockUserProfileRepository{}, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Get("/users/me", handler.GetMe)

	send := func() int {
		req := httptest.NewRequest(http.MethodGet, "/users/me", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr.Code
	}

	for i := 0; i < limit; i++ {
		if code := send(); code == http.StatusTooManyRequests {
			t.Fatalf("request %d: got 429 before limit reached", i+1)
		}
	}
	if code := send(); code != http.StatusTooManyRequests {
		t.Errorf("expected 429 after limit, got %d", code)
	}
}
