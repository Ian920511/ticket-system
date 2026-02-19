package middleware

import (
	"log/slog"
	"net/http"
	"time"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
)

// RequestLogger returns a chi-compatible middleware that logs every request
// except health check endpoints. It reads the request_id injected by
// chi's RequestID middleware, which must be installed before this one.
func RequestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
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

			ww := chimiddleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()

			next.ServeHTTP(ww, r)

			status := ww.Status()
			args := []any{
				"method",      r.Method,
				"path",        r.URL.Path,
				"status",      status,
				"duration_ms", time.Since(start).Milliseconds(),
				"bytes",       ww.BytesWritten(),
				"request_id",  chimiddleware.GetReqID(r.Context()),
			}
			switch {
			case status >= 500:
				logger.ErrorContext(r.Context(), "request", args...)
			case status >= 400:
				logger.WarnContext(r.Context(), "request", args...)
			default:
				logger.InfoContext(r.Context(), "request", args...)
			}
		})
	}
}
