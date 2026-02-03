package service

import (
	"context"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
)

type OrderService struct {
	repo  *repository.OrderRepo
	queue queue.Queue
}

func NewOrderService(
	repo *repository.OrderRepo,
	queue queue.Queue,
) *OrderService {
	return &OrderService{
		repo:  repo,
		queue: queue,
	}
}

func (s *OrderService) CreateOrder(ctx context.Context, activityID int) error {
	token, err := s.queue.Enqueue(ctx)
	if err != nil {
		return err
	}

	if err := s.queue.WaitTurn(ctx, token); err != nil {
		return err
	}

	defer s.queue.Leave(token)

	err = s.repo.TryCreateOrder(activityID)
	if err != nil {
		return err
	}

	return nil
}
