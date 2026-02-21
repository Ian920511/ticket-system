package queue

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
)

// delta captures the current value of a Gauge/Counter metric and returns a
// function that computes how much the value changed since the snapshot.
// This is the standard pattern for testing Prometheus Counters and Gauges
// because they cannot be reset between test cases within the same process.
func delta(f func() float64) func() float64 {
	before := f()
	return func() float64 { return f() - before }
}

// histogramSampleCount reads the total sample count for a named histogram
// from metrics.Registry. This is needed because testutil.ToFloat64 only
// works with Gauges and Counters, not Histograms.
func histogramSampleCount(name string) uint64 {
	mfs, err := metrics.Registry.Gather()
	if err != nil {
		return 0
	}
	for _, mf := range mfs {
		if mf.GetName() == name {
			var count uint64
			for _, m := range mf.GetMetric() {
				count += m.GetHistogram().GetSampleCount()
			}
			return count
		}
	}
	return 0
}

// histogramSum reads the total observation sum for a named histogram.
func histogramSum(name string) float64 {
	mfs, err := metrics.Registry.Gather()
	if err != nil {
		return 0
	}
	for _, mf := range mfs {
		if mf.GetName() == name {
			var sum float64
			for _, m := range mf.GetMetric() {
				sum += m.GetHistogram().GetSampleSum()
			}
			return sum
		}
	}
	return 0
}

func TestMetricsQueue_Enqueue_Success(t *testing.T) {
	deltaCounter := delta(func() float64 {
		return testutil.ToFloat64(metrics.QueueEnqueueTotal.WithLabelValues("success"))
	})
	deltaDepth := delta(func() float64 {
		return testutil.ToFloat64(metrics.QueueDepth)
	})

	q := NewMetricsQueue(NewFIFOQueue(10, 5*time.Second))
	defer q.Close()

	_, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if got := deltaCounter(); got != 1 {
		t.Errorf("queue_enqueue_total{result=success}: delta want 1, got %v", got)
	}
	if got := deltaDepth(); got != 1 {
		t.Errorf("queue_depth: delta want +1, got %v", got)
	}
}

func TestMetricsQueue_Enqueue_QueueFull(t *testing.T) {
	deltaFull := delta(func() float64 {
		return testutil.ToFloat64(metrics.QueueEnqueueTotal.WithLabelValues("queue_full"))
	})

	q := NewMetricsQueue(NewFIFOQueue(1, 5*time.Second))
	defer q.Close()

	ctx := context.Background()
	q.Enqueue(ctx, "") // fills the only slot

	_, err := q.Enqueue(ctx, "")
	if err != appErr.ErrQueueFull {
		t.Fatalf("expected ErrQueueFull, got %v", err)
	}

	if got := deltaFull(); got != 1 {
		t.Errorf("queue_enqueue_total{result=queue_full}: delta want 1, got %v", got)
	}
}

func TestMetricsQueue_Enqueue_QueueClosed(t *testing.T) {
	deltaClosed := delta(func() float64 {
		return testutil.ToFloat64(metrics.QueueEnqueueTotal.WithLabelValues("queue_closed"))
	})

	q := NewMetricsQueue(NewFIFOQueue(10, 5*time.Second))
	q.Close()

	_, err := q.Enqueue(context.Background(), "")
	if err != appErr.ErrQueueClosed {
		t.Fatalf("expected ErrQueueClosed, got %v", err)
	}

	if got := deltaClosed(); got != 1 {
		t.Errorf("queue_enqueue_total{result=queue_closed}: delta want 1, got %v", got)
	}
}

func TestMetricsQueue_Leave_DecrementsDepth(t *testing.T) {
	// Use the Inc/Dec approach: delta works correctly across instances.
	deltaDepth := delta(func() float64 {
		return testutil.ToFloat64(metrics.QueueDepth)
	})

	q := NewMetricsQueue(NewFIFOQueue(10, 5*time.Second))
	defer q.Close()

	ctx := context.Background()
	token, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if got := deltaDepth(); got != 1 {
		t.Errorf("queue_depth after Enqueue: delta want +1, got %v", got)
	}

	q.Leave(token)

	if got := deltaDepth(); got != 0 {
		t.Errorf("queue_depth after Leave: delta want 0 (back to baseline), got %v", got)
	}
}

func TestMetricsQueue_WaitTurn_ObservesDuration(t *testing.T) {
	// On success, the histogram sample count must increase by exactly 1.
	before := histogramSampleCount("queue_wait_duration_seconds")

	q := NewMetricsQueue(NewFIFOQueue(10, 5*time.Second))
	defer q.Close()

	ctx := context.Background()
	token, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if err := q.WaitTurn(ctx, token); err != nil {
		t.Fatalf("WaitTurn: %v", err)
	}

	after := histogramSampleCount("queue_wait_duration_seconds")
	if after-before != 1 {
		t.Errorf("queue_wait_duration_seconds sample count: delta want 1, got %d", after-before)
	}
}

func TestMetricsQueue_WaitTurn_NoObserveOnError(t *testing.T) {
	// On error, the histogram must NOT be updated.
	before := histogramSampleCount("queue_wait_duration_seconds")

	q := NewMetricsQueue(NewFIFOQueue(10, 5*time.Second))
	defer q.Close()

	// WaitTurn with an unknown token returns ErrQueueTimeout immediately.
	err := q.WaitTurn(context.Background(), Token("no-such-token"))
	if err != appErr.ErrQueueTimeout {
		t.Fatalf("expected ErrQueueTimeout, got %v", err)
	}

	after := histogramSampleCount("queue_wait_duration_seconds")
	if after != before {
		t.Errorf("queue_wait_duration_seconds: must not change on error, delta=%d", after-before)
	}
}
