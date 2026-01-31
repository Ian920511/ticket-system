package service

import (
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

func (s *OrderService) CreateOrder(activityID int) error {
	token, err := s.queue.Enqueue()
	if err != nil {
		return err
	}

	if err := s.queue.WaitTurn(token); err != nil {
		return err
	}

	defer s.queue.Leave(token)

	err = s.repo.TryCreateOrder(activityID)
	if err != nil {
		return err
	}

	return nil
}
