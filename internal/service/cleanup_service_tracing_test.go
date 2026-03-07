package service

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// installRecorder installs an in-memory span recorder as the global TracerProvider
// for the duration of the test. Must not be used with t.Parallel() since it
// mutates the global provider.
func installRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
	})
	return recorder
}

func newTracedCleanupSvc(repo *mockCleanupRepo) *CleanupService {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewCleanupService(repo, time.Hour, 10, 30*time.Second, logger)
}

func TestCleanupRunOnce_CreatesSpan(t *testing.T) {
	recorder := installRecorder(t)

	repo := &mockCleanupRepo{results: []int64{0}}
	svc := newTracedCleanupSvc(repo)
	svc.runOnce(context.Background())

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("want 1 span, got %d", len(spans))
	}
	if got := spans[0].Name(); got != "cleanup.tick" {
		t.Errorf("want span name %q, got %q", "cleanup.tick", got)
	}
}

func TestCleanupRunOnce_SpanAttributes(t *testing.T) {
	recorder := installRecorder(t)

	// Returns 5 items (< batchSize 10) → one batch, 5 expired.
	repo := &mockCleanupRepo{results: []int64{5}}
	svc := newTracedCleanupSvc(repo)
	svc.runOnce(context.Background())

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("want 1 span, got %d", len(spans))
	}
	span := spans[0]

	attrs := map[string]interface{}{}
	for _, a := range span.Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}

	if got := attrs["cleanup.expired_count"]; got != int64(5) {
		t.Errorf("cleanup.expired_count: want 5, got %v", got)
	}
	if got := attrs["cleanup.batch_count"]; got != int64(1) {
		t.Errorf("cleanup.batch_count: want 1, got %v", got)
	}
	if got := attrs["cleanup.drift_reconciled"]; got != false {
		t.Errorf("cleanup.drift_reconciled: want false, got %v", got)
	}
}
