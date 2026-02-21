package queue

import (
	"context"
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

func TestTracedQueue_Enqueue_CreatesSpan(t *testing.T) {
	recorder := installRecorder(t)

	q := NewTracedQueue(NewFIFOQueue(10, time.Second))
	defer q.Close()

	token, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token")
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("want 1 span, got %d", len(spans))
	}
	if got := spans[0].Name(); got != "queue.Enqueue" {
		t.Errorf("want span name %q, got %q", "queue.Enqueue", got)
	}
}

func TestTracedQueue_WaitTurn_CreatesSpan(t *testing.T) {
	recorder := installRecorder(t)

	q := NewTracedQueue(NewFIFOQueue(10, time.Second))
	defer q.Close()

	token, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("enqueue error: %v", err)
	}

	if err := q.WaitTurn(context.Background(), token); err != nil {
		t.Fatalf("wait turn error: %v", err)
	}

	// spans: one for Enqueue, one for WaitTurn
	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("want 2 spans, got %d", len(spans))
	}

	names := map[string]bool{}
	for _, s := range spans {
		names[s.Name()] = true
	}
	if !names["queue.Enqueue"] {
		t.Error("missing span: queue.Enqueue")
	}
	if !names["queue.WaitTurn"] {
		t.Error("missing span: queue.WaitTurn")
	}
}
