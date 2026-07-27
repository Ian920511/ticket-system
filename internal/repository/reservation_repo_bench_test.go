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

// seedExpiredBacklog bulk-inserts n already-lapsed active reservations on one
// tier and points ticket_stock at them, so ExpireReservationsBatch has a real
// backlog to drain and its per-tier decrement lands on a counter that matches.
//
// One user per reservation, inserted in bulk: idx_reservations_user_tier_active
// permits a single active reservation per (user, tier), and inserting tens of
// thousands of users one statement at a time would dominate the setup.
func seedExpiredBacklog(b *testing.B, n int) (activityID, tierID int64) {
	b.Helper()
	truncateAll(b)
	activityID, tierID = insertActivity(b, n)

	if _, err := testDB.Exec(`
		INSERT INTO users (id, email, password)
		SELECT gen_random_uuid(), 'bench-' || g || '@test.com', 'x'
		FROM generate_series(1, $1) g
	`, n); err != nil {
		b.Fatalf("seed users: %v", err)
	}
	if _, err := testDB.Exec(`
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at, quantity)
		SELECT gen_random_uuid(), $1, $2, u.id, 'active', now() - interval '1 minute', 1
		FROM users u
		WHERE u.email LIKE 'bench-%'
	`, activityID, tierID); err != nil {
		b.Fatalf("seed reservations: %v", err)
	}
	if _, err := testDB.Exec(
		`UPDATE ticket_stock SET active_reservations = $3 WHERE activity_id = $1 AND tier_id = $2`,
		activityID, tierID, n,
	); err != nil {
		b.Fatalf("seed stock counter: %v", err)
	}
	return activityID, tierID
}

// BenchmarkExpireReservationsBatch measures one cleanup batch against a real
// backlog, which is the number the worker's capacity actually rests on.
//
// CleanupService's ceiling is quoted as maxBatchesPerTick(10) × batchSize(100)
// per CLEANUP_INTERVAL(5s) = 200 rows/sec per pod, but that arithmetic assumes
// a batch costs nothing. A batch is one transaction doing a FOR UPDATE SKIP
// LOCKED scan, a data-modifying CTE over reservations and orders, and a stock
// decrement per tier — and a tick also gives up at CLEANUP_RUN_TIMEOUT(4s),
// whichever comes first. If a batch costs more than 400ms the timeout binds
// before the batch count does and the real ceiling is lower than the quoted
// one. This measures which.
//
// Backlog size is 100 × b.N, so -benchtime=Nx chooses it: each iteration
// drains one batch and the reported ns/op is the average over draining the
// whole backlog, which is the shape the worker actually faces.
func BenchmarkExpireReservationsBatch(b *testing.B) {
	const batchSize = 100
	seedExpiredBacklog(b, batchSize*b.N)
	repo := newRepo()
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n, err := repo.ExpireReservationsBatch(ctx, batchSize, nil)
		if err != nil {
			b.Fatalf("batch %d: %v", i, err)
		}
		if n != batchSize {
			b.Fatalf("batch %d expired %d rows, want %d — backlog exhausted early, the measurement is not what it claims", i, n, batchSize)
		}
	}
}
