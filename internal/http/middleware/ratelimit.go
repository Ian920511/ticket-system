package middleware

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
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

// keyFunc derives the rate-limit key (IP, user ID, ...) from a request.
type keyFunc func(*http.Request) string

// ipKeyFunc builds a keyFunc that identifies the caller by IP address.
func ipKeyFunc(trustProxy bool) keyFunc {
	return func(r *http.Request) string { return extractIP(trustProxy, r) }
}

// userKeyFunc identifies the caller by the AuthenticatedUser injected into
// the request context by RequireAuth. Only meaningful on routes mounted
// after RequireAuth; returns "" if absent so Allow degrades to a shared
// bucket instead of panicking (unreachable in practice given how this is
// wired, but cheap to make safe).
func userKeyFunc(r *http.Request) string {
	user, ok := r.Context().Value(UserContextKey).(AuthenticatedUser)
	if !ok {
		return ""
	}
	return user.ID.String()
}

// routeLabel returns the chi route pattern (e.g. "/reservations/{id}/confirm")
// for Prometheus labeling instead of the raw request path, so a path
// parameter (reservation/user ID) never turns into an unbounded label
// cardinality. Falls back to the raw path if unavailable.
func routeLabel(r *http.Request) string {
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if p := rctx.RoutePattern(); p != "" {
			return p
		}
	}
	return r.URL.Path
}

// ---- Redis-backed rate limiter ----

// RedisRateLimiter is a fixed-window rate limiter backed by Redis, keyed by
// an injectable keyFunc (IP or authenticated user ID). Counters are stored
// as Redis keys with TTL, enabling shared state across multiple service
// instances. Safe for concurrent use.
type RedisRateLimiter struct {
	rdb      *redis.Client
	bucket   string // namespaces this instance's Redis keys from other limiter instances
	limit    int
	window   time.Duration
	keyFunc  keyFunc
	fallback *RateLimiter // used when Redis is unavailable
}

// NewRedisRateLimiter constructs an IP-keyed RedisRateLimiter.
//   - rdb:        Redis client (shared with the rest of the application)
//   - limit:      max requests per IP per window
//   - window:     duration of each fixed window
//   - trustProxy: if true, read client IP from X-Real-IP / X-Forwarded-For first
func NewRedisRateLimiter(rdb *redis.Client, limit int, window time.Duration, trustProxy bool) *RedisRateLimiter {
	return NewRedisIPRateLimiter(rdb, "ip", limit, window, trustProxy)
}

// NewRedisIPRateLimiter constructs an IP-keyed RedisRateLimiter with its own
// bucket namespace. Use this for unauthenticated routes that must not share
// counters with the auth limiter's "ip" bucket — a user-keyed limiter is no
// alternative there, since without RequireAuth every caller would collapse
// into one shared "" key.
func NewRedisIPRateLimiter(rdb *redis.Client, bucket string, limit int, window time.Duration, trustProxy bool) *RedisRateLimiter {
	return newRedisRateLimiter(rdb, bucket, limit, window, ipKeyFunc(trustProxy))
}

// NewRedisUserRateLimiter constructs a RedisRateLimiter keyed by the
// authenticated user's ID instead of IP. bucket namespaces this limiter's
// Redis keys from any other limiter instance sharing the same Redis — two
// user-keyed limiters for the same user (e.g. a "default" and a
// "reservation" bucket) must not share one counter.
func NewRedisUserRateLimiter(rdb *redis.Client, bucket string, limit int, window time.Duration) *RedisRateLimiter {
	return newRedisRateLimiter(rdb, bucket, limit, window, userKeyFunc)
}

func newRedisRateLimiter(rdb *redis.Client, bucket string, limit int, window time.Duration, kf keyFunc) *RedisRateLimiter {
	return &RedisRateLimiter{
		rdb:      rdb,
		bucket:   bucket,
		limit:    limit,
		window:   window,
		keyFunc:  kf,
		fallback: NewRateLimiter(kf, limit, window),
	}
}

// Allow reports whether the request is within the rate limit for its key.
// Returns (true, 0) when allowed; (false, retryAfter) when denied.
// On Redis error, falls back to the in-memory RateLimiter for per-instance protection.
func (rl *RedisRateLimiter) Allow(ctx context.Context, r *http.Request) (bool, time.Duration) {
	key := "ticket:ratelimit:" + rl.bucket + ":" + rl.keyFunc(r)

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
				metrics.RateLimitedRequestsTotal.WithLabelValues(routeLabel(r)).Inc()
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

// ipEntry holds the fixed-window counter state for a single key.
type ipEntry struct {
	count     int
	windowEnd time.Time
}

// RateLimiter is a fixed-window rate limiter backed by an in-memory map,
// keyed by an injectable keyFunc. Safe for concurrent use.
type RateLimiter struct {
	mu      sync.Mutex
	entries map[string]*ipEntry
	keyFunc keyFunc
	limit   int
	window  time.Duration
	nowFunc func() time.Time
}

// NewRateLimiter constructs a RateLimiter.
//   - kf:     derives the rate-limit key (IP, user ID, ...) from a request
//   - limit:  max requests per key per window
//   - window: duration of each fixed window
func NewRateLimiter(kf keyFunc, limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		entries: make(map[string]*ipEntry),
		keyFunc: kf,
		limit:   limit,
		window:  window,
		nowFunc: time.Now,
	}
}

// SetNowFunc replaces the clock function. Exported for use in tests.
func (rl *RateLimiter) SetNowFunc(f func() time.Time) {
	rl.mu.Lock()
	rl.nowFunc = f
	rl.mu.Unlock()
}

// Allow reports whether the request is within the rate limit for its key.
// Returns (true, 0) when allowed; (false, retryAfter) when denied.
func (rl *RateLimiter) Allow(r *http.Request) (bool, time.Duration) {
	key := rl.keyFunc(r)

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.nowFunc()
	e, ok := rl.entries[key]
	if !ok || now.After(e.windowEnd) {
		e = &ipEntry{count: 1, windowEnd: now.Add(rl.window)}
		rl.entries[key] = e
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
				metrics.RateLimitedRequestsTotal.WithLabelValues(routeLabel(r)).Inc()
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
