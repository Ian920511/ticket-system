package middleware

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"ticket-system/internal/metrics"
)

// authStateEntry holds a cached user status+role pair and its expiry time.
type authStateEntry struct {
	status    string
	role      string
	expiresAt time.Time
}

// AuthStateCache wraps an AuthStateChecker with an in-process TTL cache,
// reducing per-request DB load in RequireActive and RequireAdmin at the cost
// of a bounded staleness window for both ban enforcement and role changes (a
// ban or demotion takes effect for a given user within at most ttl). It is
// safe for concurrent use. Errors from the wrapped checker (including
// ErrUserNotFound) are never cached -- only successful lookups are.
//
// Status and role are cached together, from the same underlying row and the
// same query, rather than as two independent caches: RequireActive and
// RequireAdmin on the same request (the admin routes run both) share one
// cache entry, so the second middleware's lookup is a map hit rather than a
// second DB round trip.
type AuthStateCache struct {
	mu      sync.Mutex
	entries map[uuid.UUID]*authStateEntry
	checker AuthStateChecker
	ttl     time.Duration
	nowFunc func() time.Time
}

// NewAuthStateCache constructs an AuthStateCache wrapping checker with the given TTL.
func NewAuthStateCache(checker AuthStateChecker, ttl time.Duration) *AuthStateCache {
	return &AuthStateCache{
		entries: make(map[uuid.UUID]*authStateEntry),
		checker: checker,
		ttl:     ttl,
		nowFunc: time.Now,
	}
}

// SetNowFunc replaces the clock function. Exported for use in tests.
func (c *AuthStateCache) SetNowFunc(f func() time.Time) {
	c.mu.Lock()
	c.nowFunc = f
	c.mu.Unlock()
}

// GetUserAuthState returns the cached status+role for id if present and
// unexpired, otherwise queries the wrapped checker and caches a successful
// result. The lock is released before calling the wrapped checker so a
// concurrent miss for a different user is never blocked behind an in-flight
// DB call.
func (c *AuthStateCache) GetUserAuthState(ctx context.Context, id uuid.UUID) (string, string, error) {
	c.mu.Lock()
	now := c.nowFunc()
	e, ok := c.entries[id]
	if ok && now.Before(e.expiresAt) {
		c.mu.Unlock()
		metrics.AuthStatusCacheTotal.WithLabelValues("hit").Inc()
		return e.status, e.role, nil
	}
	c.mu.Unlock()

	metrics.AuthStatusCacheTotal.WithLabelValues("miss").Inc()
	status, role, err := c.checker.GetUserAuthState(ctx, id)
	if err != nil {
		return "", "", err
	}

	c.mu.Lock()
	c.entries[id] = &authStateEntry{status: status, role: role, expiresAt: c.nowFunc().Add(c.ttl)}
	c.mu.Unlock()

	return status, role, nil
}

// StartCleanup launches a background goroutine that evicts expired entries from
// the map every interval. The goroutine exits when ctx is cancelled.
func (c *AuthStateCache) StartCleanup(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.purgeExpired()
			}
		}
	}()
}

func (c *AuthStateCache) purgeExpired() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.nowFunc()
	for id, e := range c.entries {
		if !now.Before(e.expiresAt) {
			delete(c.entries, id)
		}
	}
}
