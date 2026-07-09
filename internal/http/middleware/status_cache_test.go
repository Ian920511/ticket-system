package middleware_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"ticket-system/internal/http/middleware"
	"ticket-system/internal/metrics"

	appErr "ticket-system/internal/errors"
)

// countingStatusChecker is a UserStatusChecker test double that counts calls
// and allows its status/err to be changed mid-test (simulating an admin ban
// happening after a value has already been cached).
type countingStatusChecker struct {
	mu     sync.Mutex
	status string
	err    error
	calls  int
}

func (c *countingStatusChecker) GetUserStatus(_ context.Context, _ uuid.UUID) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.status, c.err
}

func (c *countingStatusChecker) setStatus(s string) {
	c.mu.Lock()
	c.status = s
	c.err = nil
	c.mu.Unlock()
}

func (c *countingStatusChecker) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestUserStatusCache_MissThenHit(t *testing.T) {
	checker := &countingStatusChecker{status: "active"}
	cache := middleware.NewUserStatusCache(checker, time.Minute)
	userID := uuid.New()

	status, err := cache.GetUserStatus(context.Background(), userID)
	if err != nil {
		t.Fatalf("first call: unexpected error: %v", err)
	}
	if status != "active" {
		t.Fatalf("first call: got %q, want %q", status, "active")
	}
	if got := checker.callCount(); got != 1 {
		t.Fatalf("first call: wrapped checker called %d times, want 1", got)
	}

	status, err = cache.GetUserStatus(context.Background(), userID)
	if err != nil {
		t.Fatalf("second call: unexpected error: %v", err)
	}
	if status != "active" {
		t.Fatalf("second call: got %q, want %q", status, "active")
	}
	if got := checker.callCount(); got != 1 {
		t.Errorf("second call (should be cached): wrapped checker called %d times, want 1", got)
	}
}

func TestUserStatusCache_ExpiresAfterTTL(t *testing.T) {
	checker := &countingStatusChecker{status: "active"}
	cache := middleware.NewUserStatusCache(checker, 30*time.Second)
	userID := uuid.New()

	now := time.Now()
	cache.SetNowFunc(func() time.Time { return now })

	if _, err := cache.GetUserStatus(context.Background(), userID); err != nil {
		t.Fatalf("first call: unexpected error: %v", err)
	}
	if got := checker.callCount(); got != 1 {
		t.Fatalf("first call: wrapped checker called %d times, want 1", got)
	}

	now = now.Add(31 * time.Second) // advance past the TTL

	if _, err := cache.GetUserStatus(context.Background(), userID); err != nil {
		t.Fatalf("second call: unexpected error: %v", err)
	}
	if got := checker.callCount(); got != 2 {
		t.Errorf("second call (after TTL expiry): wrapped checker called %d times, want 2", got)
	}
}

func TestUserStatusCache_StaleWithinTTL_ThenFreshAfterBanAndExpiry(t *testing.T) {
	checker := &countingStatusChecker{status: "active"}
	cache := middleware.NewUserStatusCache(checker, 30*time.Second)
	userID := uuid.New()

	now := time.Now()
	cache.SetNowFunc(func() time.Time { return now })

	// Prime the cache while the user is active.
	status, err := cache.GetUserStatus(context.Background(), userID)
	if err != nil || status != "active" {
		t.Fatalf("prime: got (%q, %v), want (\"active\", nil)", status, err)
	}

	// Admin bans the user — the source of truth changes, but the cache
	// doesn't know yet.
	checker.setStatus("banned")

	// Still within TTL: the stale "active" read must still be served. This
	// is the acceptance-criteria behavior — the middleware may still let a
	// request through during this window; the in-tx check is what protects
	// writes (see reservation_repo_test.go's *_BannedUser tests).
	status, err = cache.GetUserStatus(context.Background(), userID)
	if err != nil || status != "active" {
		t.Fatalf("within TTL: got (%q, %v), want (\"active\", nil) — stale read expected", status, err)
	}
	if got := checker.callCount(); got != 1 {
		t.Fatalf("within TTL: wrapped checker called %d times, want 1 (should be served from cache)", got)
	}

	// Advance past the TTL: the fresh "banned" status must now be observed.
	now = now.Add(31 * time.Second)
	status, err = cache.GetUserStatus(context.Background(), userID)
	if err != nil || status != "banned" {
		t.Fatalf("after TTL: got (%q, %v), want (\"banned\", nil)", status, err)
	}
	if got := checker.callCount(); got != 2 {
		t.Errorf("after TTL: wrapped checker called %d times, want 2", got)
	}
}

func TestUserStatusCache_DoesNotCacheErrors(t *testing.T) {
	checker := &countingStatusChecker{err: appErr.ErrUserNotFound}
	cache := middleware.NewUserStatusCache(checker, time.Minute)
	userID := uuid.New()

	_, err := cache.GetUserStatus(context.Background(), userID)
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Fatalf("first call: got err %v, want ErrUserNotFound", err)
	}

	_, err = cache.GetUserStatus(context.Background(), userID)
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Fatalf("second call: got err %v, want ErrUserNotFound", err)
	}

	if got := checker.callCount(); got != 2 {
		t.Errorf("wrapped checker called %d times, want 2 (errors must never be cached)", got)
	}
}

func TestUserStatusCache_IsolatesPerUser(t *testing.T) {
	checker := &countingStatusChecker{status: "active"}
	cache := middleware.NewUserStatusCache(checker, time.Minute)
	userA, userB := uuid.New(), uuid.New()

	if _, err := cache.GetUserStatus(context.Background(), userA); err != nil {
		t.Fatalf("userA: unexpected error: %v", err)
	}
	if _, err := cache.GetUserStatus(context.Background(), userB); err != nil {
		t.Fatalf("userB: unexpected error: %v", err)
	}
	if got := checker.callCount(); got != 2 {
		t.Fatalf("distinct users: wrapped checker called %d times, want 2", got)
	}

	// Both should now be cached independently.
	if _, err := cache.GetUserStatus(context.Background(), userA); err != nil {
		t.Fatalf("userA (cached): unexpected error: %v", err)
	}
	if _, err := cache.GetUserStatus(context.Background(), userB); err != nil {
		t.Fatalf("userB (cached): unexpected error: %v", err)
	}
	if got := checker.callCount(); got != 2 {
		t.Errorf("cached lookups: wrapped checker called %d times, want 2 (no new calls)", got)
	}
}

func TestUserStatusCache_ConcurrentSafe(t *testing.T) {
	// This test is intentionally NOT run with t.Parallel() to keep races detectable.
	checker := &countingStatusChecker{status: "active"}
	cache := middleware.NewUserStatusCache(checker, time.Minute)

	const goroutines = 50
	const users = 5
	ids := make([]uuid.UUID, users)
	for i := range ids {
		ids[i] = uuid.New()
	}

	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(i int) {
			defer wg.Done()
			id := ids[i%users]
			if _, err := cache.GetUserStatus(context.Background(), id); err != nil {
				t.Errorf("goroutine %d: unexpected error: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestUserStatusCache_MetricIncrement(t *testing.T) {
	deltaHit := delta(func() float64 {
		return testutil.ToFloat64(metrics.AuthStatusCacheTotal.WithLabelValues("hit"))
	})
	deltaMiss := delta(func() float64 {
		return testutil.ToFloat64(metrics.AuthStatusCacheTotal.WithLabelValues("miss"))
	})

	checker := &countingStatusChecker{status: "active"}
	cache := middleware.NewUserStatusCache(checker, time.Minute)
	userID := uuid.New()

	// First call: miss.
	if _, err := cache.GetUserStatus(context.Background(), userID); err != nil {
		t.Fatalf("first call: unexpected error: %v", err)
	}
	if got := deltaMiss(); got != 1 {
		t.Errorf("miss metric after cold call: want delta 1, got %v", got)
	}
	if got := deltaHit(); got != 0 {
		t.Errorf("hit metric after cold call: want delta 0, got %v", got)
	}

	// Second call: hit.
	if _, err := cache.GetUserStatus(context.Background(), userID); err != nil {
		t.Fatalf("second call: unexpected error: %v", err)
	}
	if got := deltaHit(); got != 1 {
		t.Errorf("hit metric after cached call: want delta 1, got %v", got)
	}
	if got := deltaMiss(); got != 1 {
		t.Errorf("miss metric after cached call: want delta 1 (unchanged), got %v", got)
	}
}

func TestUserStatusCache_RequireActive_StaleActivePassesThenForbiddenAfterTTL(t *testing.T) {
	checker := &countingStatusChecker{status: "active"}
	cache := middleware.NewUserStatusCache(checker, 30*time.Second)
	handler := middleware.RequireActive(cache)(okHandler)

	userID := uuid.New()
	now := time.Now()
	cache.SetNowFunc(func() time.Time { return now })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = injectUser(req, middleware.AuthenticatedUser{ID: userID, Email: "user@example.com", Role: "user"})

	// Request 1: primes the cache while active.
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("request 1 (active): got %d, want 200", rr.Code)
	}

	// Admin bans the user out-of-band.
	checker.setStatus("banned")

	// Request 2, within TTL: the stale cached "active" read must still let
	// the request through the middleware — this is the acceptance-criteria
	// behavior. Writes remain protected by the separate in-tx check
	// (reservation_repo.go), unaffected by this cache.
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("request 2 (banned, within TTL): got %d, want 200 (stale cache expected to still pass)", rr.Code)
	}

	// Advance past the TTL: the middleware must now observe the ban.
	now = now.Add(31 * time.Second)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("request 3 (banned, after TTL): got %d, want 403", rr.Code)
	}
}
