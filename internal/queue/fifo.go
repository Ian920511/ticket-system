package queue

import (
	"context"
	"sync"
	"time"

	appErr "ticket-system/internal/errors"

	"github.com/google/uuid"
)

type queue struct {
	mu          sync.Mutex
	cond        *sync.Cond
	queue       []queueEntry
	timeout     time.Duration
	closed      bool
	maxSize     int
	userIDs     map[string]bool  // userID → in queue
	tokenUsers  map[Token]string // token → userID (for reverse lookup on Leave)
}

type queueEntry struct {
	token      Token
	enqueuedAt time.Time
}

func NewFIFOQueue(maxSize int, timeout time.Duration) Queue {
	q := &queue{
		maxSize:    maxSize,
		timeout:    timeout,
		userIDs:    make(map[string]bool),
		tokenUsers: make(map[Token]string),
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *queue) Enqueue(ctx context.Context, userID string) (Token, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return "", appErr.ErrQueueClosed
	}

	if q.maxSize > 0 && len(q.queue) >= q.maxSize {
		return "", appErr.ErrQueueFull
	}

	if userID != "" && q.userIDs[userID] {
		return "", appErr.ErrAlreadyInQueue
	}

	token := Token(uuid.NewString())
	entry := queueEntry{
		token:      token,
		enqueuedAt: time.Now(),
	}

	q.queue = append(q.queue, entry)
	if userID != "" {
		q.userIDs[userID] = true
		q.tokenUsers[token] = userID
	}
	q.cond.Broadcast()

	go func() {
		timer := time.NewTimer(q.timeout)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			q.Leave(token)
		case <-timer.C:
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
			if uid, ok := q.tokenUsers[token]; ok {
				delete(q.userIDs, uid)
				delete(q.tokenUsers, token)
			}
			q.cond.Broadcast()
			return
		}
	}
}
