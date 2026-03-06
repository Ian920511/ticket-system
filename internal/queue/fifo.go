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
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

type queueEntry struct {
	token      Token
	enqueuedAt time.Time
}

func NewFIFOQueue(maxSize int, timeout time.Duration) Queue {
	ctx, cancel := context.WithCancel(context.Background())
	q := &queue{
		maxSize:    maxSize,
		timeout:    timeout,
		userIDs:    make(map[string]bool),
		tokenUsers: make(map[Token]string),
		ctx:        ctx,
		cancel:     cancel,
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

	// Auto-expiry: use queue lifecycle context so caller context cancellation
	// (e.g. HTTP request done) does not evict the user prematurely.
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		timer := time.NewTimer(q.timeout)
		defer timer.Stop()
		select {
		case <-q.ctx.Done():
			return // queue shutting down; Close() already broadcasts
		case <-timer.C:
			q.Leave(token)
		}
	}()

	return token, nil
}

func (q *queue) WaitTurn(ctx context.Context, token Token) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	// Broadcast on ctx cancellation so cond.Wait() can unblock.
	// The goroutine exits when WaitTurn returns (stop is closed).
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			q.cond.Broadcast()
		case <-stop:
		}
	}()
	defer close(stop)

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
			q.leave(token) // caller holds q.mu; use lock-free internal method
			return ctx.Err()
		default:
			q.cond.Wait()
		}
	}
}

func (q *queue) Close() {
	q.cancel()
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
	q.wg.Wait()
}

func (q *queue) Leave(token Token) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.leave(token)
}

// leave removes token from the queue. Caller must hold q.mu.
func (q *queue) leave(token Token) {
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
