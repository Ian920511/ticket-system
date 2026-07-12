package service

import (
	"context"
	"log/slog"
	"time"
)

// refreshTokenCleanupRepo is the subset of RefreshTokenRepo this worker needs.
type refreshTokenCleanupRepo interface {
	DeleteExpiredBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

// RefreshTokenCleanup periodically purges refresh_tokens rows that expired
// more than retention ago -- both never-used rows that simply lapsed and
// rows long past their rotation/revocation, kept only that long for audit
// value. Deliberately not folded into CleanupService: that service's
// responsibility is reservation expiry (a different domain, with its own
// batching/drift-reconciliation concerns unrelated to auth-token hygiene).
type RefreshTokenCleanup struct {
	repo      refreshTokenCleanupRepo
	interval  time.Duration
	retention time.Duration
	logger    *slog.Logger
}

func NewRefreshTokenCleanup(repo refreshTokenCleanupRepo, interval, retention time.Duration, logger *slog.Logger) *RefreshTokenCleanup {
	return &RefreshTokenCleanup{
		repo:      repo,
		interval:  interval,
		retention: retention,
		logger:    logger.With("component", "refresh_token_cleanup"),
	}
}

// Run polls on each tick until ctx is cancelled.
func (c *RefreshTokenCleanup) Run(ctx context.Context) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.runOnce(ctx)
		}
	}
}

func (c *RefreshTokenCleanup) runOnce(ctx context.Context) {
	n, err := c.repo.DeleteExpiredBefore(ctx, time.Now().Add(-c.retention))
	if err != nil {
		c.logger.ErrorContext(ctx, "refresh token cleanup failed", "error", err)
		return
	}
	if n > 0 {
		c.logger.InfoContext(ctx, "purged expired refresh tokens", "count", n)
	}
}
