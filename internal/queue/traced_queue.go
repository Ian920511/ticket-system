package queue

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"ticket-system/internal/tracing"
)

// TracedQueue wraps any Queue and records OpenTelemetry spans.
// Install it on top of MetricsQueue so both traces and metrics are captured.
type TracedQueue struct {
	inner  Queue
	tracer trace.Tracer
}

func NewTracedQueue(inner Queue) *TracedQueue {
	return &TracedQueue{
		inner:  inner,
		tracer: tracing.Tracer("ticket-system/queue"),
	}
}

func (t *TracedQueue) Enqueue(ctx context.Context, userID string) (Token, error) {
	ctx, span := t.tracer.Start(ctx, "queue.Enqueue",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	defer span.End()

	token, err := t.inner.Enqueue(ctx, userID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return token, err
	}
	span.SetAttributes(attribute.String("queue.token", string(token)))
	return token, nil
}

func (t *TracedQueue) WaitTurn(ctx context.Context, token Token) error {
	ctx, span := t.tracer.Start(ctx, "queue.WaitTurn",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String("queue.token", string(token))),
	)
	defer span.End()

	err := t.inner.WaitTurn(ctx, token)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

// Leave has no context parameter so no span is created.
func (t *TracedQueue) Leave(token Token) {
	t.inner.Leave(token)
}

func (t *TracedQueue) Close() {
	t.inner.Close()
}
