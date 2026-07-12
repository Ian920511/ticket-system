package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"

	"ticket-system/internal/http/middleware"
	"ticket-system/internal/metrics"
)

// rlOKHandler is a simple HTTP handler that always returns 200 OK.
var rlOKHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
})

// newRequest builds a test request with the given RemoteAddr.
func newRequest(remoteAddr string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = remoteAddr
	return req
}

// newTestRedisLimiter creates a RedisRateLimiter backed by an in-process miniredis.
// The miniredis instance and Redis client are cleaned up automatically via t.Cleanup.
func newTestRedisLimiter(t *testing.T, limit int, window time.Duration, trustProxy bool) (*middleware.RedisRateLimiter, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	return middleware.NewRedisRateLimiter(rdb, limit, window, trustProxy), mr
}

// newUserRequest builds a test request with an AuthenticatedUser for the
// given userID injected into context, the same way RequireAuth would.
func newUserRequest(userID uuid.UUID) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/reservations", nil)
	user := middleware.AuthenticatedUser{ID: userID, Email: "user@example.com", Role: "user"}
	ctx := context.WithValue(req.Context(), middleware.UserContextKey, user)
	return req.WithContext(ctx)
}

// newTestRedisUserLimiter creates a user-keyed RedisRateLimiter backed by an
// in-process miniredis.
func newTestRedisUserLimiter(t *testing.T, rdb *redis.Client, bucket string, limit int, window time.Duration) *middleware.RedisRateLimiter {
	t.Helper()
	return middleware.NewRedisUserRateLimiter(rdb, bucket, limit, window)
}

// newTestRedis creates an in-process miniredis client, cleaned up via t.Cleanup.
func newTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	return rdb
}

func TestRateLimit_AllowsUnderLimit(t *testing.T) {
	const limit = 5
	rl, _ := newTestRedisLimiter(t, limit, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("1.2.3.4:9000"))
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200", i+1, rr.Code)
		}
	}
}

func TestRateLimit_DeniesAtLimit(t *testing.T) {
	const limit = 3
	rl, _ := newTestRedisLimiter(t, limit, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("10.0.0.1:80"))
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d (should be allowed): got %d, want 200", i+1, rr.Code)
		}
	}

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, newRequest("10.0.0.1:80"))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("request %d (should be denied): got %d, want 429", limit+1, rr.Code)
	}
}

func TestRateLimit_WindowReset(t *testing.T) {
	const limit = 3
	rl, mr := newTestRedisLimiter(t, limit, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	// Exhaust the window.
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("2.2.2.2:1"))
	}
	// Confirm it is now rate-limited.
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, newRequest("2.2.2.2:1"))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("pre-reset: expected 429, got %d", rr.Code)
	}

	// Advance miniredis clock past the window so the key expires.
	mr.FastForward(time.Minute + time.Second)

	// Should be allowed again.
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("2.2.2.2:1"))
		if rr.Code != http.StatusOK {
			t.Fatalf("post-reset request %d: got %d, want 200", i+1, rr.Code)
		}
	}
}

func TestRateLimit_ResponseFormat(t *testing.T) {
	rl, _ := newTestRedisLimiter(t, 0, time.Minute, false) // limit=0 → every request denied
	handler := rl.Middleware()(rlOKHandler)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, newRequest("3.3.3.3:1"))

	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("status: got %d, want 429", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type: got %q, want %q", ct, "application/json")
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Error != "rate limit exceeded" {
		t.Errorf("error message: got %q, want %q", body.Error, "rate limit exceeded")
	}
}

func TestRateLimit_RetryAfterHeader(t *testing.T) {
	rl, _ := newTestRedisLimiter(t, 0, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, newRequest("4.4.4.4:1"))

	ra := rr.Header().Get("Retry-After")
	if ra == "" {
		t.Fatal("Retry-After header missing on 429 response")
	}
	n, err := strconv.Atoi(ra)
	if err != nil {
		t.Fatalf("Retry-After is not an integer: %q", ra)
	}
	if n <= 0 {
		t.Errorf("Retry-After should be > 0, got %d", n)
	}
}

func TestRateLimit_IsolatesIPs(t *testing.T) {
	const limit = 3
	rl, _ := newTestRedisLimiter(t, limit, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("5.5.5.5:1"))
		if rr.Code != http.StatusOK {
			t.Fatalf("IP-A request %d: got %d, want 200", i+1, rr.Code)
		}
	}
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("6.6.6.6:2"))
		if rr.Code != http.StatusOK {
			t.Fatalf("IP-B request %d: got %d, want 200", i+1, rr.Code)
		}
	}
}

func TestRateLimit_ConcurrentSafe(t *testing.T) {
	// This test is intentionally NOT run with t.Parallel() to keep races detectable.
	const limit = 5
	const goroutines = 50

	rl, _ := newTestRedisLimiter(t, limit, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	var allowed atomic.Int64
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, newRequest("7.7.7.7:1"))
			if rr.Code == http.StatusOK {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := allowed.Load(); got != limit {
		t.Errorf("concurrent allowed: got %d, want %d", got, limit)
	}
}

func TestRateLimit_TrustProxyXRealIP(t *testing.T) {
	const limit = 2
	rl, _ := newTestRedisLimiter(t, limit, time.Minute, true) // trustProxy=true
	handler := rl.Middleware()(rlOKHandler)

	for i := 0; i < limit; i++ {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = "127.0.0.1:1234" // proxy address
		req.Header.Set("X-Real-IP", "9.9.9.9")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d via X-Real-IP: got %d, want 200", i+1, rr.Code)
		}
	}

	// Next request from the same X-Real-IP should be denied.
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("X-Real-IP", "9.9.9.9")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("X-Real-IP rate limit: got %d, want 429", rr.Code)
	}
}

func TestRateLimit_TrustProxyFallback(t *testing.T) {
	// When trustProxy=true but no proxy headers are set, RemoteAddr is used.
	const limit = 2
	rl, _ := newTestRedisLimiter(t, limit, time.Minute, true)
	handler := rl.Middleware()(rlOKHandler)

	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("8.8.8.8:80"))
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200", i+1, rr.Code)
		}
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, newRequest("8.8.8.8:80"))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("fallback to RemoteAddr: got %d, want 429", rr.Code)
	}
}

func TestRateLimit_MetricIncrement(t *testing.T) {
	deltaRateLimited := delta(func() float64 {
		return testutil.ToFloat64(metrics.RateLimitedRequestsTotal.WithLabelValues("/login"))
	})

	rl, _ := newTestRedisLimiter(t, 1, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	// First request: allowed — metric must NOT increment.
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = "11.11.11.11:1"
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if got := deltaRateLimited(); got != 0 {
		t.Errorf("metric after allowed request: want delta 0, got %v", got)
	}

	// Second request: denied — metric MUST increment.
	req = httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = "11.11.11.11:1"
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if got := deltaRateLimited(); got != 1 {
		t.Errorf("metric after denied request: want delta 1, got %v", got)
	}
}

func TestRateLimit_FallbackToMemory_WhenRedisUnavailable(t *testing.T) {
	// Point to a non-existent Redis — every command will error.
	rdb := redis.NewClient(&redis.Options{
		Addr:        "localhost:1",
		DialTimeout: 10 * time.Millisecond,
	})
	t.Cleanup(func() { rdb.Close() })

	const limit = 3
	rl := middleware.NewRedisRateLimiter(rdb, limit, time.Minute, false)
	handler := rl.Middleware()(rlOKHandler)

	// First `limit` requests must be allowed by the in-memory fallback.
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newRequest("9.9.9.9:1"))
		if rr.Code != http.StatusOK {
			t.Fatalf("fallback: request %d got %d, want 200", i+1, rr.Code)
		}
	}

	// The (limit+1)-th request must be denied by the in-memory fallback.
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, newRequest("9.9.9.9:1"))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("fallback: request %d got %d, want 429", limit+1, rr.Code)
	}
}

func TestRateLimit_UserKey_DeniesAtLimit(t *testing.T) {
	const limit = 3
	rdb := newTestRedis(t)
	rl := newTestRedisUserLimiter(t, rdb, "default", limit, time.Minute)
	handler := rl.Middleware()(rlOKHandler)

	userID := uuid.New()
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newUserRequest(userID))
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d (should be allowed): got %d, want 200", i+1, rr.Code)
		}
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, newUserRequest(userID))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("request %d (should be denied): got %d, want 429", limit+1, rr.Code)
	}
}

func TestRateLimit_UserKey_IsolatesUsers(t *testing.T) {
	const limit = 3
	rdb := newTestRedis(t)
	rl := newTestRedisUserLimiter(t, rdb, "default", limit, time.Minute)
	handler := rl.Middleware()(rlOKHandler)

	userA, userB := uuid.New(), uuid.New()
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newUserRequest(userA))
		if rr.Code != http.StatusOK {
			t.Fatalf("user-A request %d: got %d, want 200", i+1, rr.Code)
		}
	}
	// user-A is now exhausted; user-B must have its own independent budget.
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newUserRequest(userB))
		if rr.Code != http.StatusOK {
			t.Fatalf("user-B request %d: got %d, want 200", i+1, rr.Code)
		}
	}
}

// TestRateLimit_BucketIsolation proves the bucket namespacing in the Redis
// key (not just the key-func) is doing real work: two limiter instances for
// different buckets, keyed by the SAME user ID, must maintain independent
// counters. Without the "ticket:ratelimit:"+bucket+":" prefix, hitting the
// "default" bucket's limit would also silently exhaust the "reservation"
// bucket's budget for that user.
func TestRateLimit_BucketIsolation(t *testing.T) {
	const limit = 3
	rdb := newTestRedis(t)
	rlDefault := newTestRedisUserLimiter(t, rdb, "default", limit, time.Minute)
	rlReservation := newTestRedisUserLimiter(t, rdb, "reservation", limit, time.Minute)
	handlerDefault := rlDefault.Middleware()(rlOKHandler)
	handlerReservation := rlReservation.Middleware()(rlOKHandler)

	userID := uuid.New()

	// Exhaust the "default" bucket for this user.
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handlerDefault.ServeHTTP(rr, newUserRequest(userID))
		if rr.Code != http.StatusOK {
			t.Fatalf("default bucket request %d: got %d, want 200", i+1, rr.Code)
		}
	}
	rr := httptest.NewRecorder()
	handlerDefault.ServeHTTP(rr, newUserRequest(userID))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("default bucket should now be exhausted: got %d, want 429", rr.Code)
	}

	// The same user against the "reservation" bucket must be unaffected.
	for i := 0; i < limit; i++ {
		rr := httptest.NewRecorder()
		handlerReservation.ServeHTTP(rr, newUserRequest(userID))
		if rr.Code != http.StatusOK {
			t.Fatalf("reservation bucket request %d: got %d, want 200 (bucket namespacing broken)", i+1, rr.Code)
		}
	}
}

// TestRateLimit_UserKey_MissingContextDoesNotPanic covers the defensive
// empty-string fallback in userKeyFunc. Unreachable in production (this
// bucket is only ever wired onto routes mounted after RequireAuth), but
// cheap to confirm it degrades rather than panicking.
func TestRateLimit_UserKey_MissingContextDoesNotPanic(t *testing.T) {
	const limit = 1
	rdb := newTestRedis(t)
	rl := newTestRedisUserLimiter(t, rdb, "default", limit, time.Minute)
	handler := rl.Middleware()(rlOKHandler)

	req := httptest.NewRequest(http.MethodPost, "/reservations", nil) // no AuthenticatedUser in context
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rr.Code)
	}
}
