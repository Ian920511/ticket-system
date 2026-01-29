package service

import (
	"time"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/retry"
)

type OrderService struct {
	repo   *repository.OrderRepo
	gate   queue.Gate
	policy retry.Policy
}

func NewOrderService(
	repo *repository.OrderRepo,
	gate queue.Gate,
	policy retry.Policy,
) *OrderService {
	return &OrderService{
		repo:   repo,
		gate:   gate,
		policy: policy,
	}
}

func (s *OrderService) CreateOrder(activityID int) error {
	if !s.gate.TryEnter() {
		return appErr.ErrQueueFull
	}
	defer s.gate.Leave()

	var err error

	for i := 0; i < s.policy.MaxAttempts; i++ {
		err = s.repo.TryCreateOrder(activityID)
		if err == nil {
			return nil
		}

		if err == appErr.ErrSoldOut {
			time.Sleep(s.policy.Delay)
			continue
		}

		return err
	}

	return appErr.ErrRetryExceed
}
