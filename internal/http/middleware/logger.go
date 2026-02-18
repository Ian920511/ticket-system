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

			logger.InfoContext(r.Context(), "request",
				"method",      r.Method,
				"path",        r.URL.Path,
				"status",      ww.Status(),
				"duration_ms", time.Since(start).Milliseconds(),
				"bytes",       ww.BytesWritten(),
				"request_id",  chimiddleware.GetReqID(r.Context()),
			)
		})
	}
}
