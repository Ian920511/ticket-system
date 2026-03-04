package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	appErr "ticket-system/internal/errors"
)

// ── Mock type ─────────────────────────────────────────────────────────────────

type mockCleanupRepo struct {
	// results[i] is the success value for the i-th call to ExpireReservationsBatch.
	// errs[i], if non-nil, is returned instead (error takes priority over results).
	results   []int64
	errs      []error
	callCount int

	reconcileResult int64
	reconcileErr    error
	reconcileCalled int
}

func (m *mockCleanupRepo) ExpireReservationsBatch(_ context.Context, _ int) (int64, error) {
	i := m.callCount
	m.callCount++
	if i < len(m.errs) && m.errs[i] != nil {
		return 0, m.errs[i]
	}
	if i < len(m.results) {
		return m.results[i], nil
	}
	return 0, nil
}

func (m *mockCleanupRepo) ReconcileCounters(_ context.Context) (int64, error) {
	m.reconcileCalled++
	return m.reconcileResult, m.reconcileErr
}

// ── Helper ────────────────────────────────────────────────────────────────────

func newCleanupSvc(repo *mockCleanupRepo, batchSize int) *CleanupService {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewCleanupService(repo, time.Hour, batchSize, 30*time.Second, logger)
}

// ── Tests ─────────────────────────────────────────────────────────────────────

func TestCleanupRunOnce_NothingToExpire(t *testing.T) {
	repo := &mockCleanupRepo{results: []int64{0}}
	svc := newCleanupSvc(repo, 10)
	svc.runOnce(context.Background())
	if repo.callCount != 1 {
		t.Errorf("expected 1 call, got %d", repo.callCount)
	}
}

func TestCleanupRunOnce_PartialBatch(t *testing.T) {
	// Returns 3 which is < batchSize(10) → stops after one batch.
	repo := &mockCleanupRepo{results: []int64{3}}
	svc := newCleanupSvc(repo, 10)
	svc.runOnce(context.Background())
	if repo.callCount != 1 {
		t.Errorf("expected 1 call, got %d", repo.callCount)
	}
}

func TestCleanupRunOnce_FullBatchThenDone(t *testing.T) {
	// First batch full (10), second batch empty → 2 calls total.
	repo := &mockCleanupRepo{results: []int64{10, 0}}
	svc := newCleanupSvc(repo, 10)
	svc.runOnce(context.Background())
	if repo.callCount != 2 {
		t.Errorf("expected 2 calls, got %d", repo.callCount)
	}
}

func TestCleanupRunOnce_MaxBatchesCapped(t *testing.T) {
	// Always returns batchSize → stops at maxBatchesPerTick (10).
	repo := &mockCleanupRepo{results: []int64{5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5}}
	svc := newCleanupSvc(repo, 5)
	svc.runOnce(context.Background())
	if repo.callCount != 10 {
		t.Errorf("expected 10 calls (maxBatchesPerTick), got %d", repo.callCount)
	}
}

func TestCleanupRunOnce_RepoError(t *testing.T) {
	repo := &mockCleanupRepo{errs: []error{errors.New("db error")}}
	svc := newCleanupSvc(repo, 10)
	// Should not panic; should stop after the first failed call.
	svc.runOnce(context.Background())
	if repo.callCount != 1 {
		t.Errorf("expected 1 call before break, got %d", repo.callCount)
	}
}

func TestCleanupRunOnce_DriftReconcileAndRetry(t *testing.T) {
	// First call: drift error → reconcile → retry returns partial batch → done.
	repo := &mockCleanupRepo{
		errs:            []error{appErr.ErrActiveReservationsDrift},
		results:         []int64{0, 3}, // call 0 uses errs[0]; call 1 uses results[1]
		reconcileResult: 1,
	}
	svc := newCleanupSvc(repo, 10)
	svc.runOnce(context.Background())
	if repo.reconcileCalled != 1 {
		t.Errorf("expected reconcile called once, got %d", repo.reconcileCalled)
	}
	// callCount: 1 (drift) + 1 (retry) = 2
	if repo.callCount != 2 {
		t.Errorf("expected 2 ExpireReservationsBatch calls, got %d", repo.callCount)
	}
}

func TestCleanupRunOnce_DriftReconcileFailure(t *testing.T) {
	// Drift detected but reconciliation itself fails → break.
	repo := &mockCleanupRepo{
		errs:         []error{appErr.ErrActiveReservationsDrift},
		reconcileErr: errors.New("reconcile db error"),
	}
	svc := newCleanupSvc(repo, 10)
	svc.runOnce(context.Background())
	if repo.reconcileCalled != 1 {
		t.Errorf("expected reconcile called once, got %d", repo.reconcileCalled)
	}
	if repo.callCount != 1 {
		t.Errorf("expected 1 ExpireReservationsBatch call, got %d", repo.callCount)
	}
}

func TestCleanupRunOnce_DriftReconcileOnlyOnce(t *testing.T) {
	// Drift occurs twice in the same tick; reconcile only fires on the first occurrence.
	// The second drift error is treated as a regular fatal error → break.
	repo := &mockCleanupRepo{
		errs: []error{
			appErr.ErrActiveReservationsDrift, // call 0: triggers reconcile + retry
			appErr.ErrActiveReservationsDrift, // call 1: driftReconciled=true → fatal break
		},
		reconcileResult: 1,
	}
	svc := newCleanupSvc(repo, 10)
	svc.runOnce(context.Background())
	if repo.reconcileCalled != 1 {
		t.Errorf("expected reconcile called exactly once, got %d", repo.reconcileCalled)
	}
	if repo.callCount != 2 {
		t.Errorf("expected 2 ExpireReservationsBatch calls, got %d", repo.callCount)
	}
}

// blockingRepo blocks ExpireReservationsBatch until ctx is cancelled.
type blockingRepo struct{}

func (b *blockingRepo) ExpireReservationsBatch(ctx context.Context, _ int) (int64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func (b *blockingRepo) ReconcileCounters(_ context.Context) (int64, error) {
	return 0, nil
}

func TestCleanupRunOnce_RespectsContextTimeout(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewCleanupService(&blockingRepo{}, time.Hour, 10, 50*time.Millisecond, logger)

	tickCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	svc.runOnce(tickCtx)

	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("runOnce blocked for %v, expected to return within ~50ms", elapsed)
	}
	if !errors.Is(tickCtx.Err(), context.DeadlineExceeded) {
		t.Errorf("expected DeadlineExceeded, got %v", tickCtx.Err())
	}
}
