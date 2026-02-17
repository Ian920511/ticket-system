package service

import (
	"context"
	"log"
	"time"

	"ticket-system/internal/repository"
)

type CleanupService struct {
	repo              *repository.ReservationRepo
	interval          time.Duration
	batchSize         int
	maxBatchesPerTick int
}

func NewCleanupService(
	repo *repository.ReservationRepo,
	interval time.Duration,
	batchSize int,
) *CleanupService {
	return &CleanupService{
		repo:              repo,
		interval:          interval,
		batchSize:         batchSize,
		maxBatchesPerTick: 10,
	}
}

func (s *CleanupService) Run(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	log.Println("[cleanup] started")

	for {
		select {
		case <-ctx.Done():
			log.Println("[cleanup] stopped")
			return

		case <-ticker.C:
			s.runOnce(ctx)
		}
	}
}

func (s *CleanupService) runOnce(ctx context.Context) {
	var totalExpired int64

	for i := 0; i < s.maxBatchesPerTick; i++ {
		expired, err := s.repo.ExpireReservationsBatch(ctx, s.batchSize)
		if err != nil {
			log.Println("[cleanup] find expired error:", err)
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

	if totalExpired > 0 {
		log.Printf("[cleanup] expired %d reservations\n", totalExpired)
	}
}
