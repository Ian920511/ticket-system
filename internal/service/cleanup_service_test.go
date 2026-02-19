package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

// ── Mock type ─────────────────────────────────────────────────────────────────

type mockCleanupRepo struct {
	results   []int64 // per-call return values for ExpireReservationsBatch
	err       error   // returned on first call if set
	callCount int
}

func (m *mockCleanupRepo) ExpireReservationsBatch(_ context.Context, _ int) (int64, error) {
	i := m.callCount
	m.callCount++
	if m.err != nil && i == 0 {
		return 0, m.err
	}
	if i < len(m.results) {
		return m.results[i], nil
	}
	return 0, nil
}

// ── Helper ────────────────────────────────────────────────────────────────────

func newCleanupSvc(repo *mockCleanupRepo, batchSize int) *CleanupService {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewCleanupService(repo, time.Hour, batchSize, logger)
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
	repo := &mockCleanupRepo{err: errors.New("db error")}
	svc := newCleanupSvc(repo, 10)
	// Should not panic; should stop after the first failed call.
	svc.runOnce(context.Background())
	if repo.callCount != 1 {
		t.Errorf("expected 1 call before break, got %d", repo.callCount)
	}
}
