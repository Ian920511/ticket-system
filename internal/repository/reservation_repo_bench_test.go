package repository_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// BenchmarkCreateReservation measures a single CreateReservation call
// end-to-end (ban check + already-purchased check + the atomic stock UPDATE
// + reservation INSERT, all in one transaction). Each iteration uses a
// distinct, never-before-used user: the already-purchased check would
// otherwise short-circuit before the stock UPDATE on a repeated user against
// the same activity, hiding the real cost of the hot path. total_quantity is
// seeded to exactly b.N so stock is never exhausted mid-run.
func BenchmarkCreateReservation(b *testing.B) {
	truncateAll(b)
	activityID, activityIDTier := insertActivity(b, b.N)
	users := make([]uuid.UUID, b.N)
	for i := range users {
		users[i] = insertUser(b)
	}
	repo := newRepo()
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, users[i], 30*time.Second, 1); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkCreateReservation_Parallel measures concurrent CreateReservation
// throughput against a shared activity, the signal that actually matters for
// DB connection-pool sizing (a sequential loop says nothing about pool
// contention). b.RunParallel distributes exactly b.N iterations across its
// worker goroutines, so pre-sizing the users slice to b.N and indexing it
// with an atomic counter is race-free and exhausts it exactly once.
func BenchmarkCreateReservation_Parallel(b *testing.B) {
	truncateAll(b)
	activityID, activityIDTier := insertActivity(b, b.N)
	users := make([]uuid.UUID, b.N)
	for i := range users {
		users[i] = insertUser(b)
	}
	repo := newRepo()
	ctx := context.Background()

	var idx atomic.Int64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			i := idx.Add(1) - 1
			if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, users[i], 30*time.Second, 1); err != nil {
				b.Fatal(err)
			}
		}
	})
}
