package middleware

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ticket-system/internal/metrics"
)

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
	ip := rl.extractIP(r)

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

// extractIP returns the client IP from the request.
// When trustProxy is false (default), uses r.RemoteAddr to prevent spoofing.
// When trustProxy is true, checks X-Real-IP, then X-Forwarded-For, then RemoteAddr.
func (rl *RateLimiter) extractIP(r *http.Request) string {
	if rl.trustProxy {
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
