package queue

import (
	"context"
	"sync"

	appErr "ticket-system/internal/errors"

	"github.com/google/uuid"
)

type queue struct {
	mu      sync.Mutex
	cond    *sync.Cond
	queue   []Token
	closed  bool
	maxSize int
}

func NewFIFOQueue(maxSize int) Queue {
	q := &queue{
		maxSize: maxSize,
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *queue) Enqueue(ctx context.Context) (Token, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return "", appErr.ErrQueueClosed
	}

	if q.maxSize > 0 && len(q.queue) >= q.maxSize {
		return "", appErr.ErrQueueFull
	}

	token := Token(uuid.NewString())
	q.queue = append(q.queue, token)

	go func() {
		<-ctx.Done()
		q.Leave(token)
	}()

	q.cond.Broadcast()
	return token, nil
}

func (q *queue) WaitTurn(ctx context.Context, token Token) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	for {
		if q.closed {
			return appErr.ErrQueueClosed
		}

		if len(q.queue) > 0 && q.queue[0] == token {
			return nil
		}

		select {
		case <-ctx.Done():
			q.Leave(token)
			return ctx.Err()
		default:
			q.cond.Wait()
		}
	}
}

func (q *queue) Leave(token Token) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.queue) == 0 {
		return
	}

	for i, t := range q.queue {
		if t == token {
			q.queue = append(q.queue[:i], q.queue[i+1:]...)
			q.cond.Broadcast()
			return
		}
	}
}
