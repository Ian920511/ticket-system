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
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"

	apphttp "ticket-system/internal/http"
	httpmw "ticket-system/internal/http/middleware"
	"ticket-system/internal/metrics"
	"ticket-system/internal/repository"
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
		req := httptest.NewRequest(http.MethodPost, "/reservations", bytes.NewBufferString(`{"activity_id":1,"quantity":1}`))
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

// sendN drives limit allowed requests then one over, asserting the (limit+1)-th
// is the first to be rejected. reqFn builds a fresh request per call (some
// routes need a fresh path segment, e.g. a new UUID, per attempt).
func sendN(t *testing.T, r *chi.Mux, limit int, reqFn func() *http.Request) {
	t.Helper()
	send := func() int {
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, reqFn())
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

func TestRateLimitWiring_ConfirmReservation(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewReservationHandler(&mockReservationService{}, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/reservations/{id}/confirm", handler.ConfirmReservation)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/reservations/"+uuid.New().String()+"/confirm", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_Checkout(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewReservationHandler(&mockReservationService{}, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/reservations/{id}/checkout", handler.Checkout)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/reservations/"+uuid.New().String()+"/checkout", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_CancelReservation(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewReservationHandler(&mockReservationService{}, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Delete("/reservations/{id}", handler.CancelReservation)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodDelete, "/reservations/"+uuid.New().String(), nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_Refund(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewOrderHandler(&mockOrderRepository{}, &mockOrderService{}, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/orders/{id}/refund", handler.Refund)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/orders/1/refund", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_ActivityCreate(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewActivityHandler(&mockActivityRepository{}, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/activities", handler.CreateActivity)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/activities", bytes.NewBufferString(`{"name":"Test","total_tickets":10,"price_cents":100}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_ActivityUpdate(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewActivityHandler(&mockActivityRepository{}, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Put("/activities/{id}", handler.UpdateActivity)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodPut, "/activities/1", bytes.NewBufferString(`{"name":"Test","total_tickets":10,"price_cents":100}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_UpdateUserRole(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewUserHandler(&mockUserProfileRepository{}, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/users/{id}/role", handler.UpdateUserRole)

	targetID := uuid.New().String()
	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/users/"+targetID+"/role", bytes.NewBufferString(`{"role":"admin"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_BanUser(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewUserHandler(&mockUserProfileRepository{}, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/users/{id}/ban", handler.BanUser)

	targetID := uuid.New().String()
	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/users/"+targetID+"/ban", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_UnbanUser(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewUserHandler(&mockUserProfileRepository{}, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Delete("/users/{id}/ban", handler.UnbanUser)

	targetID := uuid.New().String()
	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodDelete, "/users/"+targetID+"/ban", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

// TestRateLimitWiring_MetricLabelUsesRoutePattern guards against the
// unbounded-cardinality bug a raw r.URL.Path label would reintroduce now
// that rate-limited routes carry {id} path segments: hitting the same route
// pattern with a different UUID in the path each time must still accumulate
// under one fixed label, not fan out into one series per UUID.
func TestRateLimitWiring_MetricLabelUsesRoutePattern(t *testing.T) {
	const limit = 1
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewReservationHandler(&mockReservationService{}, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Post("/reservations/{id}/confirm", handler.ConfirmReservation)

	const pattern = "/reservations/{id}/confirm"
	before := testutil.ToFloat64(metrics.RateLimitedRequestsTotal.WithLabelValues(pattern))

	send := func() int {
		req := httptest.NewRequest(http.MethodPost, "/reservations/"+uuid.New().String()+"/confirm", nil)
		req.RemoteAddr = "42.42.42.42:1"
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr.Code
	}

	if code := send(); code == http.StatusTooManyRequests {
		t.Fatalf("first request got 429 before limit reached")
	}
	if code := send(); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after limit, got %d", code)
	}

	after := testutil.ToFloat64(metrics.RateLimitedRequestsTotal.WithLabelValues(pattern))
	if after-before != 1 {
		t.Errorf("metric under route-pattern label %q: want delta 1, got %v (raw-path cardinality regression?)", pattern, after-before)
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

// newPublicRLMiddleware mirrors newRLMiddleware but builds the IP-keyed
// "public" bucket used by the unauthenticated read routes.
func newPublicRLMiddleware(t *testing.T, limit int) func(http.Handler) http.Handler {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	return httpmw.NewRedisIPRateLimiter(rdb, "public", limit, time.Minute, false).Middleware()
}

func TestRateLimitWiring_ListActivities(t *testing.T) {
	const limit = 3
	rl := newPublicRLMiddleware(t, limit)
	handler := apphttp.NewActivityHandler(&mockActivityRepository{}, noopLogger())
	r := chi.NewRouter()
	// No authInjectMW: this route is public in main.go, keyed by IP.
	r.With(rl).Get("/activities", handler.ListActivities)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/activities", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_GetActivity(t *testing.T) {
	const limit = 3
	rl := newPublicRLMiddleware(t, limit)
	handler := apphttp.NewActivityHandler(&mockActivityRepository{}, noopLogger())
	r := chi.NewRouter()
	r.With(rl).Get("/activities/{id}", handler.GetActivity)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/activities/1", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

// TestRateLimitWiring_PublicBucket_IsolatedPerIP guards the reason "public"
// is IP-keyed rather than user-keyed: without RequireAuth every caller would
// share one "" user key, so a second IP must still be admitted after the
// first IP is exhausted.
func TestRateLimitWiring_PublicBucket_IsolatedPerIP(t *testing.T) {
	const limit = 2
	rl := newPublicRLMiddleware(t, limit)
	handler := apphttp.NewActivityHandler(&mockActivityRepository{}, noopLogger())
	r := chi.NewRouter()
	r.With(rl).Get("/activities", handler.ListActivities)

	send := func(remoteAddr string) int {
		req := httptest.NewRequest(http.MethodGet, "/activities", nil)
		req.RemoteAddr = remoteAddr
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr.Code
	}

	for i := 0; i < limit; i++ {
		if code := send("1.2.3.4:9000"); code == http.StatusTooManyRequests {
			t.Fatalf("request %d: got 429 before limit reached", i+1)
		}
	}
	if code := send("1.2.3.4:9000"); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for exhausted IP, got %d", code)
	}
	if code := send("5.6.7.8:9000"); code == http.StatusTooManyRequests {
		t.Errorf("different IP got 429: public bucket is not isolated per IP")
	}
}

func TestRateLimitWiring_GetReservation(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	// getReservation must be non-nil: the handler dereferences the returned
	// reservation, and this test only cares about the 429 wiring.
	svc := &mockReservationService{getReservation: &repository.Reservation{}}
	handler := apphttp.NewReservationHandler(svc, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Get("/reservations/{id}", handler.GetReservation)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/reservations/"+uuid.New().String(), nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_GetOrders(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewOrderHandler(&mockOrderRepository{}, &mockOrderService{}, testRequestTimeout, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Get("/orders", handler.GetOrders)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/orders", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}

func TestRateLimitWiring_ListUsers(t *testing.T) {
	const limit = 3
	rl := newRLMiddleware(t, limit)
	handler := apphttp.NewUserHandler(&mockUserProfileRepository{}, noopLogger())
	r := chi.NewRouter()
	r.Use(authInjectMW)
	r.With(rl).Get("/admin/users", handler.ListUsers)

	sendN(t, r, limit, func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
		req.RemoteAddr = "1.2.3.4:9000"
		return req
	})
}
