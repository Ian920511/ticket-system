package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

type mockRefreshTokenCleanupRepo struct {
	deleteExpiredBefore func(ctx context.Context, cutoff time.Time) (int64, error)
}

func (m *mockRefreshTokenCleanupRepo) DeleteExpiredBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	return m.deleteExpiredBefore(ctx, cutoff)
}

func TestRefreshTokenCleanup_RunOnce_DeletesAndLogs(t *testing.T) {
	var gotCutoff time.Time
	repo := &mockRefreshTokenCleanupRepo{
		deleteExpiredBefore: func(_ context.Context, cutoff time.Time) (int64, error) {
			gotCutoff = cutoff
			return 3, nil
		},
	}

	retention := 24 * time.Hour
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := NewRefreshTokenCleanup(repo, time.Second, retention, logger)

	before := time.Now().Add(-retention)
	c.runOnce(context.Background())
	after := time.Now().Add(-retention)

	if gotCutoff.Before(before) || gotCutoff.After(after) {
		t.Errorf("expected cutoff around now-retention, got %v (want between %v and %v)", gotCutoff, before, after)
	}
}

func TestRefreshTokenCleanup_RunOnce_ErrorDoesNotPanic(t *testing.T) {
	repo := &mockRefreshTokenCleanupRepo{
		deleteExpiredBefore: func(_ context.Context, _ time.Time) (int64, error) {
			return 0, errors.New("db down")
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := NewRefreshTokenCleanup(repo, time.Second, 24*time.Hour, logger)

	// Must not panic; the error is logged and the tick simply produces no
	// deletions -- the next tick retries from scratch.
	c.runOnce(context.Background())
}

func TestRefreshTokenCleanup_Run_StopsOnContextCancel(t *testing.T) {
	calls := make(chan struct{}, 10)
	repo := &mockRefreshTokenCleanupRepo{
		deleteExpiredBefore: func(_ context.Context, _ time.Time) (int64, error) {
			calls <- struct{}{}
			return 0, nil
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := NewRefreshTokenCleanup(repo, 5*time.Millisecond, time.Hour, logger)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()

	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("expected at least one tick to fire")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("expected Run to return after context cancellation")
	}
}
