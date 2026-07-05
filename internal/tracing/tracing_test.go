package tracing_test

import (
	"context"
	"testing"

	"ticket-system/internal/tracing"
)

// TestSetupDisabled_NoopProvider is the smoke test for the default
// (TRACING_ENABLED=false) path: Setup installs a noop provider, Tracer
// returns a usable tracer whose spans are noop, and shutdown is a no-op.
func TestSetupDisabled_NoopProvider(t *testing.T) {
	shutdown, err := tracing.Setup(context.Background(), tracing.Config{Enabled: false})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if shutdown == nil {
		t.Fatal("expected non-nil shutdown func")
	}

	ctx, span := tracing.Tracer("smoke").Start(context.Background(), "op")
	if ctx == nil {
		t.Fatal("expected non-nil context from Start")
	}
	if span.SpanContext().IsValid() {
		t.Error("expected noop span (invalid span context) when tracing is disabled")
	}
	span.End()

	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}
