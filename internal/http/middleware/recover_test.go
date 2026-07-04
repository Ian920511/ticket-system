package middleware_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel/trace"

	"ticket-system/internal/http/middleware"
	"ticket-system/internal/metrics"
)

// panicChain builds a router mirroring main.go's middleware order
// (RequestMetrics → RequestLogger → Recoverer) with a panicking handler.
func panicChain(logger *slog.Logger, panicValue any) *chi.Mux {
	r := chi.NewRouter()
	r.Use(middleware.RequestMetrics())
	r.Use(middleware.RequestLogger(logger))
	r.Use(middleware.Recoverer(logger))
	r.Post("/panic", func(w http.ResponseWriter, r *http.Request) {
		panic(panicValue)
	})
	return r
}

// logLines parses newline-delimited slog JSON output into maps.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if raw == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("unmarshal log line %q: %v", raw, err)
		}
		lines = append(lines, m)
	}
	return lines
}

func findLog(lines []map[string]any, msg string) map[string]any {
	for _, m := range lines {
		if m["msg"] == msg {
			return m
		}
	}
	return nil
}

// TestRecoverer_PanicBecomes500 verifies the R-04 acceptance criteria: a
// panicking handler yields a 500 JSON response, an error log with the panic
// value and stack, and a 5xx increment on the HTTP request metric recorded by
// the outer RequestMetrics middleware.
func TestRecoverer_PanicBecomes500(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	router := panicChain(logger, "boom")

	metric500 := delta(func() float64 {
		return testutil.ToFloat64(metrics.HTTPRequestsTotal.WithLabelValues("POST", "/panic", "500"))
	})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panic", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"internal server error"}` {
		t.Fatalf("unexpected body: %s", got)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %q", ct)
	}

	lines := logLines(t, &buf)
	panicLog := findLog(lines, "panic recovered")
	if panicLog == nil {
		t.Fatalf("expected a 'panic recovered' log line, got: %v", lines)
	}
	if panicLog["level"] != "ERROR" {
		t.Fatalf("expected ERROR level, got %v", panicLog["level"])
	}
	if panicLog["panic"] != "boom" {
		t.Fatalf("expected panic value 'boom', got %v", panicLog["panic"])
	}
	if stack, _ := panicLog["stack"].(string); !strings.Contains(stack, "recover_test.go") {
		t.Fatalf("expected stack trace pointing at the panicking handler, got %q", stack)
	}

	// The outer RequestLogger must still observe the 500 written by Recoverer.
	reqLog := findLog(lines, "request")
	if reqLog == nil {
		t.Fatal("expected a request log line")
	}
	if status, _ := reqLog["status"].(float64); status != 500 {
		t.Fatalf("expected request log status 500, got %v", reqLog["status"])
	}

	if got := metric500(); got != 1 {
		t.Fatalf("expected http_requests_total{500} to increase by 1, got %v", got)
	}
}

// TestRecoverer_LogsTraceIDs verifies the panic log carries trace correlation
// fields when the request context holds a valid span context.
func TestRecoverer_LogsTraceIDs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	router := panicChain(logger, "boom-traced")

	traceID, _ := trace.TraceIDFromHex("0123456789abcdef0123456789abcdef")
	spanID, _ := trace.SpanIDFromHex("0123456789abcdef")
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})

	req := httptest.NewRequest(http.MethodPost, "/panic", nil)
	req = req.WithContext(trace.ContextWithSpanContext(req.Context(), sc))
	router.ServeHTTP(httptest.NewRecorder(), req)

	panicLog := findLog(logLines(t, &buf), "panic recovered")
	if panicLog == nil {
		t.Fatal("expected a 'panic recovered' log line")
	}
	if panicLog["trace_id"] != traceID.String() {
		t.Fatalf("expected trace_id %s, got %v", traceID, panicLog["trace_id"])
	}
	if panicLog["span_id"] != spanID.String() {
		t.Fatalf("expected span_id %s, got %v", spanID, panicLog["span_id"])
	}
}

// TestRecoverer_RepanicsErrAbortHandler verifies the net/http abort sentinel
// is passed through untouched instead of being converted into a 500.
func TestRecoverer_RepanicsErrAbortHandler(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	r := chi.NewRouter()
	r.Use(middleware.Recoverer(logger))
	r.Post("/abort", func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	})

	defer func() {
		if rvr := recover(); rvr != http.ErrAbortHandler {
			t.Fatalf("expected http.ErrAbortHandler to be re-panicked, got %v", rvr)
		}
		if buf.Len() != 0 {
			t.Fatalf("expected no log output for ErrAbortHandler, got %s", buf.String())
		}
	}()
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/abort", nil))
}
