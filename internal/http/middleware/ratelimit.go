package middleware

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"ticket-system/internal/metrics"
)

// atomicIncr atomically increments the request counter for KEYS[1] and sets its
// TTL (ARGV[1] milliseconds) on the first call. Returns the post-increment count.
var atomicIncr = redis.NewScript(`
local count = redis.call('INCR', KEYS[1])
if count == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return count
`)

// extractIP returns the client IP from the request.
// When trustProxy is false (default), uses r.RemoteAddr to prevent spoofing.
// When trustProxy is true, checks X-Real-IP, then X-Forwarded-For, then RemoteAddr.
func extractIP(trustProxy bool, r *http.Request) string {
	if trustProxy {
		if ip := r.Header.Get("X-Real-IP"); ip != "" {
			return strings.TrimSpace(ip)
		}
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			// X-Forwarded-For may be "client, proxy1, proxy2" — take the leftmost.
			if i := strings.IndexByte(fwd, ','); i >= 0 {
				return strings.TrimSpace(fwd[:i])
			}
			return strings.TrimSpace(fwd)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ---- Redis-backed rate limiter ----

// RedisRateLimiter is a per-IP fixed-window rate limiter backed by Redis.
// Counters are stored as Redis keys with TTL, enabling shared state across
// multiple service instances. Safe for concurrent use.
type RedisRateLimiter struct {
	rdb        *redis.Client
	limit      int
	window     time.Duration
	trustProxy bool
	fallback   *RateLimiter // used when Redis is unavailable
}

// NewRedisRateLimiter constructs a RedisRateLimiter.
//   - rdb:        Redis client (shared with the rest of the application)
//   - limit:      max requests per IP per window
//   - window:     duration of each fixed window
//   - trustProxy: if true, read client IP from X-Real-IP / X-Forwarded-For first
func NewRedisRateLimiter(rdb *redis.Client, limit int, window time.Duration, trustProxy bool) *RedisRateLimiter {
	return &RedisRateLimiter{
		rdb:        rdb,
		limit:      limit,
		window:     window,
		trustProxy: trustProxy,
		fallback:   NewRateLimiter(limit, window, trustProxy),
	}
}

// Allow reports whether the request is within the rate limit for its source IP.
// Returns (true, 0) when allowed; (false, retryAfter) when denied.
// On Redis error, falls back to the in-memory RateLimiter for per-instance protection.
func (rl *RedisRateLimiter) Allow(ctx context.Context, r *http.Request) (bool, time.Duration) {
	ip := extractIP(rl.trustProxy, r)
	key := "ticket:ratelimit:" + ip

	count, err := atomicIncr.Run(ctx, rl.rdb, []string{key}, max(int64(1), rl.window.Milliseconds())).Int64()
	if err != nil {
		// Redis unavailable: fall back to in-memory limiter for per-instance protection.
		return rl.fallback.Allow(r)
	}
	if int(count) > rl.limit {
		ttl, err := rl.rdb.TTL(ctx, key).Result()
		if err != nil || ttl < 0 {
			ttl = rl.window
		}
		return false, ttl
	}
	return true, 0
}

// StartCleanup launches a background goroutine that periodically evicts expired
// entries from the in-memory fallback map. The goroutine exits when ctx is cancelled.
// Call this once after constructing a RedisRateLimiter.
func (rl *RedisRateLimiter) StartCleanup(ctx context.Context, interval time.Duration) {
	rl.fallback.StartCleanup(ctx, interval)
}

// Middleware returns a chi-compatible middleware that enforces the rate limit.
// Denied requests receive HTTP 429 with a Retry-After header.
func (rl *RedisRateLimiter) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			allowed, retryAfter := rl.Allow(r.Context(), r)
			if !allowed {
				metrics.RateLimitedRequestsTotal.WithLabelValues(r.URL.Path).Inc()
				// Add 1 second to be conservative — ensures the window has actually closed.
				w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
				writeJSONError(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ---- In-memory rate limiter (kept as a no-Redis fallback) ----

// ipEntry holds the fixed-window counter state for a single IP address.
type ipEntry struct {
	count     int
	windowEnd time.Time
}

// RateLimiter is a per-IP fixed-window rate limiter backed by an in-memory map.
// It is safe for concurrent use.
type RateLimiter struct {
	mu         sync.Mutex
	entries    map[string]*ipEntry
	limit      int
	window     time.Duration
	trustProxy bool
	nowFunc    func() time.Time
}

// NewRateLimiter constructs a RateLimiter.
//   - limit:      max requests per IP per window
//   - window:     duration of each fixed window
//   - trustProxy: if true, read client IP from X-Real-IP / X-Forwarded-For first
func NewRateLimiter(limit int, window time.Duration, trustProxy bool) *RateLimiter {
	return &RateLimiter{
		entries:    make(map[string]*ipEntry),
		limit:      limit,
		window:     window,
		trustProxy: trustProxy,
		nowFunc:    time.Now,
	}
}

// SetNowFunc replaces the clock function. Exported for use in tests.
func (rl *RateLimiter) SetNowFunc(f func() time.Time) {
	rl.mu.Lock()
	rl.nowFunc = f
	rl.mu.Unlock()
}

// Allow reports whether the request is within the rate limit for its source IP.
// Returns (true, 0) when allowed; (false, retryAfter) when denied.
func (rl *RateLimiter) Allow(r *http.Request) (bool, time.Duration) {
	ip := extractIP(rl.trustProxy, r)

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.nowFunc()
	e, ok := rl.entries[ip]
	if !ok || now.After(e.windowEnd) {
		e = &ipEntry{count: 1, windowEnd: now.Add(rl.window)}
		rl.entries[ip] = e
	} else {
		e.count++
	}
	if e.count > rl.limit {
		return false, e.windowEnd.Sub(now)
	}
	return true, 0
}

// Middleware returns a chi-compatible middleware that enforces the rate limit.
// Denied requests receive HTTP 429 with a Retry-After header.
func (rl *RateLimiter) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			allowed, retryAfter := rl.Allow(r)
			if !allowed {
				metrics.RateLimitedRequestsTotal.WithLabelValues(r.URL.Path).Inc()
				// Add 1 second to be conservative — ensures the window has actually closed.
				w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
				writeJSONError(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// StartCleanup launches a background goroutine that evicts expired entries from
// the map every interval. The goroutine exits when ctx is cancelled.
func (rl *RateLimiter) StartCleanup(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				rl.purgeExpired()
			}
		}
	}()
}

func (rl *RateLimiter) purgeExpired() {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := rl.nowFunc()
	for ip, e := range rl.entries {
		if now.After(e.windowEnd) {
			delete(rl.entries, ip)
		}
	}
}
