package middleware

import (
	"net/http"
	"strconv"
	"time"

	chi "github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"

	"ticket-system/internal/metrics"
)

// RequestMetrics returns a chi-compatible middleware that records Prometheus
// HTTP metrics for every request except health check endpoints.
//
// Implementation note: chi's RoutePattern() is only available AFTER
// next.ServeHTTP returns (routing happens inside chi's handler chain).
// For this reason, http_requests_in_flight is a simple unlabelled gauge
// (incremented before dispatch, decremented after). All other metrics
// that need the route pattern label are recorded after the handler returns.
func RequestMetrics() func(http.Handler) http.Handler {
	skip := map[string]bool{
		"/healthz": true,
		"/readyz":  true,
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if skip[r.URL.Path] {
				next.ServeHTTP(w, r)
				return
			}

			metrics.HTTPRequestsInFlight.Inc()
			defer metrics.HTTPRequestsInFlight.Dec()

			ww := chimiddleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()

			next.ServeHTTP(ww, r)

			// RoutePattern is populated only after the handler chain runs.
			// Falls back to raw URL path (should not happen for registered routes).
			routePattern := r.URL.Path
			if rctx := chi.RouteContext(r.Context()); rctx != nil {
				if p := rctx.RoutePattern(); p != "" {
					routePattern = p
				}
			}

			statusStr := strconv.Itoa(ww.Status())
			elapsed := time.Since(start).Seconds()

			metrics.HTTPRequestsTotal.WithLabelValues(r.Method, routePattern, statusStr).Inc()
			metrics.HTTPRequestDuration.WithLabelValues(r.Method, routePattern, statusStr).Observe(elapsed)
			metrics.HTTPResponseSizeBytes.WithLabelValues(r.Method, routePattern, statusStr).Observe(float64(ww.BytesWritten()))
		})
	}
}
