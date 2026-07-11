package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
	"ticket-system/internal/tracing"
)

// cleanupRepository is the subset of repository.ReservationRepo used by CleanupService.
type cleanupRepository interface {
	ExpireReservationsBatch(ctx context.Context, limit int, excludeActivityIDs []int64) (int64, error)
	ReconcileCounters(ctx context.Context) (fixed int64, failed []int64, err error)
}

type CleanupService struct {
	repo              cleanupRepository
	interval          time.Duration
	batchSize         int
	maxBatchesPerTick int
	runTimeout        time.Duration
	logger            *slog.Logger
	tracer            trace.Tracer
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
		tracer:            tracing.Tracer("ticket-system/cleanup"),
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
			result := "ok"
			if errors.Is(tickCtx.Err(), context.DeadlineExceeded) {
				result = "timeout"
				s.logger.WarnContext(ctx, "cleanup tick timed out", "timeout", s.runTimeout)
			}
			metrics.CleanupTickTotal.WithLabelValues(result).Inc()
			cancel()
		}
	}
}

func (s *CleanupService) runOnce(ctx context.Context) {
	ctx, span := s.tracer.Start(ctx, "cleanup.tick", trace.WithSpanKind(trace.SpanKindInternal))
	defer span.End()

	start := time.Now()
	var totalExpired int64
	batchCount := 0
	driftReconciled := false // reconcile at most once per tick
	// Tick-local: activities whose counters ReconcileCounters could not
	// repair (CHECK-violating reality). Excluded from expire batches for the
	// rest of this tick so one corrupt activity can't wedge everyone else's
	// expiry; next tick retries from scratch.
	var quarantine []int64

	for i := 0; i < s.maxBatchesPerTick; i++ {
		batchCount++
		expired, err := s.repo.ExpireReservationsBatch(ctx, s.batchSize, quarantine)
		if err != nil {
			if !driftReconciled && errors.Is(err, appErr.ErrActiveReservationsDrift) {
				fixed, failed, rErr := s.repo.ReconcileCounters(ctx)
				if rErr != nil {
					s.logger.ErrorContext(ctx, "counter reconciliation failed", "error", rErr)
					break
				}
				metrics.CounterDriftReconcileTotal.Add(float64(fixed))
				s.logger.WarnContext(ctx, "counter drift reconciled", "activities_fixed", fixed)
				if len(failed) > 0 {
					metrics.CounterReconcileFailedTotal.Add(float64(len(failed)))
					quarantine = failed
					s.logger.ErrorContext(ctx, "counter reconciliation rejected by CHECK constraint — data corruption suspected, manual intervention required",
						"activity_ids", failed)
				}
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

	span.SetAttributes(
		attribute.Int64("cleanup.expired_count", totalExpired),
		attribute.Int("cleanup.batch_count", batchCount),
		attribute.Bool("cleanup.drift_reconciled", driftReconciled),
		attribute.Int("cleanup.reconcile_failed_count", len(quarantine)),
	)

	// Always observe — even 0 confirms the cleanup loop is running.
	metrics.CleanupExpiredPerRun.Observe(float64(totalExpired))
	metrics.CleanupTickDuration.Observe(time.Since(start).Seconds())

	if totalExpired > 0 {
		metrics.ReservationExpiredTotal.Add(float64(totalExpired))
		s.logger.InfoContext(ctx, "expired reservations", "count", totalExpired)
	}

	s.logger.DebugContext(ctx, "cleanup tick", "expired_count", totalExpired)
}
