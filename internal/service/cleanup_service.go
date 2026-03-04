package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
)

// cleanupRepository is the subset of repository.ReservationRepo used by CleanupService.
type cleanupRepository interface {
	ExpireReservationsBatch(ctx context.Context, limit int) (int64, error)
	ReconcileCounters(ctx context.Context) (int64, error)
}

type CleanupService struct {
	repo              cleanupRepository
	interval          time.Duration
	batchSize         int
	maxBatchesPerTick int
	runTimeout        time.Duration
	logger            *slog.Logger
}

func NewCleanupService(
	repo cleanupRepository,
	interval time.Duration,
	batchSize int,
	runTimeout time.Duration,
	logger *slog.Logger,
) *CleanupService {
	return &CleanupService{
		repo:              repo,
		interval:          interval,
		batchSize:         batchSize,
		maxBatchesPerTick: 10,
		runTimeout:        runTimeout,
		logger:            logger.With("component", "cleanup"),
	}
}

func (s *CleanupService) Run(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	s.logger.Info("started")

	for {
		select {
		case <-ctx.Done():
			s.logger.Info("stopped")
			return

		case <-ticker.C:
			tickCtx, cancel := context.WithTimeout(ctx, s.runTimeout)
			s.runOnce(tickCtx)
			if errors.Is(tickCtx.Err(), context.DeadlineExceeded) {
				s.logger.WarnContext(ctx, "cleanup tick timed out", "timeout", s.runTimeout)
			}
			cancel()
		}
	}
}

func (s *CleanupService) runOnce(ctx context.Context) {
	var totalExpired int64
	driftReconciled := false // reconcile at most once per tick

	for i := 0; i < s.maxBatchesPerTick; i++ {
		expired, err := s.repo.ExpireReservationsBatch(ctx, s.batchSize)
		if err != nil {
			if !driftReconciled && errors.Is(err, appErr.ErrActiveReservationsDrift) {
				fixed, rErr := s.repo.ReconcileCounters(ctx)
				if rErr != nil {
					s.logger.ErrorContext(ctx, "counter reconciliation failed", "error", rErr)
					break
				}
				metrics.CounterDriftReconcileTotal.Add(float64(fixed))
				s.logger.WarnContext(ctx, "counter drift reconciled", "activities_fixed", fixed)
				driftReconciled = true
				continue
			}
			s.logger.ErrorContext(ctx, "expire batch failed", "error", err)
			break
		}

		if expired == 0 {
			break
		}

		totalExpired += expired

		if int(expired) < s.batchSize {
			break
		}
	}

	// Always observe — even 0 confirms the cleanup loop is running.
	metrics.CleanupExpiredPerRun.Observe(float64(totalExpired))

	if totalExpired > 0 {
		metrics.ReservationExpiredTotal.Add(float64(totalExpired))
		s.logger.InfoContext(ctx, "expired reservations", "count", totalExpired)
	}

	s.logger.DebugContext(ctx, "cleanup tick", "expired_count", totalExpired)
}
