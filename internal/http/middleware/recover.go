package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"go.opentelemetry.io/otel/trace"
)

// Recoverer returns a chi-compatible middleware that converts handler panics
// into 500 responses with the project's JSON error envelope. It must be
// installed after RequestMetrics and RequestLogger so both still observe the
// 500 through their wrapped response writers.
//
// http.ErrAbortHandler is re-panicked: net/http uses it as a sentinel to
// abort the connection without logging, and masking it would break that.
func Recoverer(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				rvr := recover()
				if rvr == nil {
					return
				}
				if rvr == http.ErrAbortHandler {
					panic(rvr)
				}

				args := []any{
					"panic",      fmt.Sprint(rvr),
					"stack",      string(debug.Stack()),
					"method",     r.Method,
					"path",       r.URL.Path,
					"request_id", chimiddleware.GetReqID(r.Context()),
				}
				if spanCtx := trace.SpanFromContext(r.Context()).SpanContext(); spanCtx.IsValid() {
					args = append(args,
						"trace_id", spanCtx.TraceID().String(),
						"span_id", spanCtx.SpanID().String(),
					)
				}
				logger.ErrorContext(r.Context(), "panic recovered", args...)

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"internal server error"}` + "\n"))
			}()

			next.ServeHTTP(w, r)
		})
	}
}
