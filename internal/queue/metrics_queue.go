package queue

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
)

// MetricsQueue wraps any Queue and records Prometheus metrics.
// It satisfies the Queue interface so it can be used as a drop-in replacement.
type MetricsQueue struct {
	inner Queue
	depth atomic.Int64
}

func NewMetricsQueue(inner Queue) *MetricsQueue {
	return &MetricsQueue{inner: inner}
}

func (m *MetricsQueue) Enqueue(ctx context.Context, userID string) (Token, error) {
	token, err := m.inner.Enqueue(ctx, userID)
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrQueueFull):
			metrics.QueueEnqueueTotal.WithLabelValues("queue_full").Inc()
		case errors.Is(err, appErr.ErrQueueClosed):
			metrics.QueueEnqueueTotal.WithLabelValues("queue_closed").Inc()
		case errors.Is(err, appErr.ErrAlreadyInQueue):
			metrics.QueueEnqueueTotal.WithLabelValues("already_in_queue").Inc()
		default:
			metrics.QueueEnqueueTotal.WithLabelValues("error").Inc()
		}
		return token, err
	}

	metrics.QueueEnqueueTotal.WithLabelValues("success").Inc()
	m.depth.Add(1)
	metrics.QueueDepth.Inc()
	return token, nil
}

func (m *MetricsQueue) WaitTurn(ctx context.Context, token Token) error {
	start := time.Now()
	err := m.inner.WaitTurn(ctx, token)
	if err == nil {
		metrics.QueueWaitDuration.Observe(time.Since(start).Seconds())
	}
	return err
}

func (m *MetricsQueue) Leave(token Token) {
	m.inner.Leave(token)
	newDepth := m.depth.Add(-1)
	if newDepth < 0 {
		// Guard against double-Leave: clamp the per-instance counter and the gauge.
		m.depth.Store(0)
		metrics.QueueDepth.Set(0)
	} else {
		metrics.QueueDepth.Dec()
	}
}

func (m *MetricsQueue) Close() {
	m.inner.Close()
}
