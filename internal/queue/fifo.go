package queue

import (
	"sync"

	appErr "ticket-system/internal/errors"

	"github.com/google/uuid"
)

type queue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []Token
	closed bool
}

func NewFIFOQueue() Queue {
	q := &queue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *queue) Enqueue() (Token, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return "", appErr.ErrQueueClosed
	}

	token := Token(uuid.NewString())
	q.queue = append(q.queue, token)
	return token, nil
}

func (q *queue) WaitTurn(token Token) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	for {
		if q.closed {
			return appErr.ErrQueueClosed
		}

		if len(q.queue) > 0 && q.queue[0] == token {
			return nil
		}

		q.cond.Wait()
	}
}

func (q *queue) Leave(token Token) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.queue) == 0 {
		return
	}

	if q.queue[0] == token {
		q.queue = q.queue[1:]
		q.cond.Broadcast()
	}
}
