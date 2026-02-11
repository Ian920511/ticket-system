package service

import (
	"context"
	"log"
	"time"

	"ticket-system/internal/repository"
)

type CleanupService struct {
	repo      *repository.ReservationRepo
	interval  time.Duration
	batchSize int
}

func NewCleanupService(
	repo *repository.ReservationRepo,
	interval time.Duration,
	batchSize int,
) *CleanupService {
	return &CleanupService{
		repo:      repo,
		interval:  interval,
		batchSize: batchSize,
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

	ids, err := s.repo.FindExpiredReservations(ctx, s.batchSize)
	if err != nil {
		log.Println("[cleanup] find expired error:", err)
		return
	}

	for _, id := range ids {
		if err := s.repo.ExpireReservation(ctx, id); err != nil {
			log.Println("[cleanup] expire error:", err)
		}
	}

	if len(ids) > 0 {
		log.Printf("[cleanup] expired %d reservations\n", len(ids))
	}
}
