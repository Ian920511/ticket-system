package queue

import (
	"context"
	"sync"
	"time"

	appErr "ticket-system/internal/errors"

	"github.com/google/uuid"
)

type queue struct {
	mu      sync.Mutex
	cond    *sync.Cond
	queue   []queueEntry
	timeout time.Duration
	closed  bool
	maxSize int
}

type queueEntry struct {
	token      Token
	enqueuedAt time.Time
}

func NewFIFOQueue(maxSize int, timeout time.Duration) Queue {
	q := &queue{
		maxSize: maxSize,
		timeout: timeout,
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
	entry := queueEntry{
		token:      token,
		enqueuedAt: time.Now(),
	}

	q.queue = append(q.queue, entry)
	q.cond.Broadcast()

	go func() {
		select {
		case <-ctx.Done():
			q.Leave(token)
		case <-time.After(q.timeout):
			q.Leave(token)
		}
	}()

	return token, nil
}

func (q *queue) WaitTurn(ctx context.Context, token Token) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	for {

		found := false
		for _, e := range q.queue {
			if e.token == token {
				found = true
				break
			}
		}

		if !found {
			return appErr.ErrQueueTimeout
		}

		if q.closed {
			return appErr.ErrQueueClosed
		}

		if len(q.queue) > 0 && q.queue[0].token == token {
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

func (q *queue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.cond.Broadcast()
}

func (q *queue) Leave(token Token) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.queue) == 0 {
		return
	}

	for i, e := range q.queue {
		if e.token == token {
			q.queue = append(q.queue[:i], q.queue[i+1:]...)
			q.cond.Broadcast()
			return
		}
	}
}
