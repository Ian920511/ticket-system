package middleware

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"ticket-system/internal/metrics"
)

// statusEntry holds a cached user status and its expiry time.
type statusEntry struct {
	status    string
	expiresAt time.Time
}

// UserStatusCache wraps a UserStatusChecker with an in-process TTL cache,
// reducing per-request DB load in RequireActive at the cost of a bounded ban
// enforcement delay (a ban takes effect for a given user within at most ttl).
// It is safe for concurrent use. Errors from the wrapped checker (including
// ErrUserNotFound) are never cached — only successful lookups are.
type UserStatusCache struct {
	mu      sync.Mutex
	entries map[uuid.UUID]*statusEntry
	checker UserStatusChecker
	ttl     time.Duration
	nowFunc func() time.Time
}

// NewUserStatusCache constructs a UserStatusCache wrapping checker with the given TTL.
func NewUserStatusCache(checker UserStatusChecker, ttl time.Duration) *UserStatusCache {
	return &UserStatusCache{
		entries: make(map[uuid.UUID]*statusEntry),
		checker: checker,
		ttl:     ttl,
		nowFunc: time.Now,
	}
}

// SetNowFunc replaces the clock function. Exported for use in tests.
func (c *UserStatusCache) SetNowFunc(f func() time.Time) {
	c.mu.Lock()
	c.nowFunc = f
	c.mu.Unlock()
}

// GetUserStatus returns the cached status for id if present and unexpired,
// otherwise queries the wrapped checker and caches a successful result.
// The lock is released before calling the wrapped checker so a concurrent
// miss for a different user is never blocked behind an in-flight DB call.
func (c *UserStatusCache) GetUserStatus(ctx context.Context, id uuid.UUID) (string, error) {
	c.mu.Lock()
	now := c.nowFunc()
	e, ok := c.entries[id]
	if ok && now.Before(e.expiresAt) {
		c.mu.Unlock()
		metrics.AuthStatusCacheTotal.WithLabelValues("hit").Inc()
		return e.status, nil
	}
	c.mu.Unlock()

	metrics.AuthStatusCacheTotal.WithLabelValues("miss").Inc()
	status, err := c.checker.GetUserStatus(ctx, id)
	if err != nil {
		return "", err
	}

	c.mu.Lock()
	c.entries[id] = &statusEntry{status: status, expiresAt: c.nowFunc().Add(c.ttl)}
	c.mu.Unlock()

	return status, nil
}

// StartCleanup launches a background goroutine that evicts expired entries from
// the map every interval. The goroutine exits when ctx is cancelled.
func (c *UserStatusCache) StartCleanup(ctx context.Context, interval time.Duration) {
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

func (c *UserStatusCache) purgeExpired() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.nowFunc()
	for id, e := range c.entries {
		if !now.Before(e.expiresAt) {
			delete(c.entries, id)
		}
	}
}
