package queue

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	appErr "ticket-system/internal/errors"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// atomicEnqueue atomically checks total queue depth (waiting + processing) and
// pushes the token if under capacity. Returns -1 if at capacity, otherwise the
// new list length.
// KEYS[1]: list key, KEYS[2]: processing key,
// ARGV[1]: maxSize (0 = unlimited), ARGV[2]: token value.
var atomicEnqueue = redis.NewScript(`
local maxSize = tonumber(ARGV[1])
if maxSize > 0 then
  local waiting = redis.call('LLEN', KEYS[1])
  local processing = redis.call('LLEN', KEYS[2])
  if waiting + processing >= maxSize then
    return -1
  end
end
return redis.call('LPUSH', KEYS[1], ARGV[2])
`)

// waitEntry holds in-process channels for a single queued token.
//   - ready: dispatcher → WaitTurn (buffered 1). nil = your turn.
//   - done:  WaitTurn/Leave → dispatcher (closed to unblock after processing).
//   - doneOnce: ensures done is closed exactly once (race: Leave vs WaitTurn.closeCh).
type waitEntry struct {
	ready    chan error
	done     chan struct{}
	doneOnce sync.Once
}

// RedisQueue is a Redis-backed FIFO queue.
//
// Ordering/dedup/crash-recovery live in Redis:
//   - LPUSH ticket:queue:list       → enqueue (head)
//   - BLMOVE list → processing RIGHT LEFT → dispatcher pops tail (FIFO) + crash-safe
//   - SET  ticket:queue:user:{id} NX PX  → SETNX dedup with TTL
//   - SET  ticket:queue:token:{t}   PX   → reverse lookup for cleanup
//
// WaitTurn signaling uses in-process Go channels (single-instance only).
// Close() broadcasts via closeCh so WaitTurn callers unblock without requiring
// individual channel sends (which would deadlock if the dispatcher already filled
// the buffered ready channel).
type RedisQueue struct {
	rdb     *redis.Client
	timeout time.Duration
	maxSize int

	// Redis key names
	listKey  string // "ticket:queue:list"
	procKey  string // "ticket:queue:processing"
	userFmt  string // "ticket:queue:user:%s"
	tokenFmt string // "ticket:queue:token:%s"

	mu      sync.Mutex
	waiters map[Token]*waitEntry
	closed  bool

	// closeCh is closed once when Close() is called; WaitTurn selects on it.
	closeCh   chan struct{}
	closeOnce sync.Once

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewRedisQueue creates a Redis-backed FIFO queue, recovers any orphaned tokens
// from a prior crash, and starts the background dispatcher goroutine.
func NewRedisQueue(rdb *redis.Client, maxSize int, timeout time.Duration) Queue {
	ctx, cancel := context.WithCancel(context.Background())
	q := &RedisQueue{
		rdb:      rdb,
		timeout:  timeout,
		maxSize:  maxSize,
		listKey:  "ticket:queue:list",
		procKey:  "ticket:queue:processing",
		userFmt:  "ticket:queue:user:%s",
		tokenFmt: "ticket:queue:token:%s",
		waiters:  make(map[Token]*waitEntry),
		closeCh:  make(chan struct{}),
		ctx:      ctx,
		cancel:   cancel,
	}
	q.recoverOrphans(ctx)
	q.wg.Add(1)
	go q.dispatch()
	return q
}

// recoverOrphans cleans up tokens stranded in the processing list by a prior crash.
// Called synchronously at startup before the dispatcher goroutine starts.
func (q *RedisQueue) recoverOrphans(ctx context.Context) {
	tokens, err := q.rdb.LRange(ctx, q.procKey, 0, -1).Result()
	if err != nil || len(tokens) == 0 {
		return
	}
	for _, t := range tokens {
		userID, err := q.rdb.Get(ctx, fmt.Sprintf(q.tokenFmt, t)).Result()
		if err == nil && userID != "" {
			q.rdb.Del(ctx, fmt.Sprintf(q.userFmt, userID))
		}
		q.rdb.Del(ctx, fmt.Sprintf(q.tokenFmt, t))
	}
	q.rdb.Del(ctx, q.procKey)
}

// Enqueue adds userID to the waiting list using LPUSH (items are consumed from the
// tail by BLMOVE in the dispatcher, giving FIFO order). Returns a token or an error.
func (q *RedisQueue) Enqueue(ctx context.Context, userID string) (Token, error) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return "", appErr.ErrQueueClosed
	}
	q.mu.Unlock()

	token := Token(uuid.NewString())

	// SETNX dedup: only one queued entry per userID.
	if userID != "" {
		ok, err := q.rdb.SetNX(ctx, fmt.Sprintf(q.userFmt, userID), string(token), q.timeout).Result()
		if err != nil {
			return "", fmt.Errorf("queue: setnx user: %w", err)
		}
		if !ok {
			return "", appErr.ErrAlreadyInQueue
		}
		// Reverse lookup (token → userID) used by Leave/cleanup.
		if err := q.rdb.Set(ctx, fmt.Sprintf(q.tokenFmt, token), userID, q.timeout).Err(); err != nil {
			q.rdb.Del(context.Background(), fmt.Sprintf(q.userFmt, userID))
			return "", fmt.Errorf("queue: set token: %w", err)
		}
	}

	entry := &waitEntry{
		ready: make(chan error, 1),
		done:  make(chan struct{}),
	}

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		if userID != "" {
			q.rdb.Del(context.Background(), fmt.Sprintf(q.userFmt, userID))
			q.rdb.Del(context.Background(), fmt.Sprintf(q.tokenFmt, token))
		}
		return "", appErr.ErrQueueClosed
	}
	q.waiters[token] = entry
	q.mu.Unlock()

	// atomicEnqueue: (LLEN list + LLEN proc) check + LPUSH in one Lua script — eliminates TOCTOU.
	result, err := atomicEnqueue.Run(ctx, q.rdb, []string{q.listKey, q.procKey}, q.maxSize, string(token)).Int64()
	if err != nil {
		q.mu.Lock()
		delete(q.waiters, token)
		q.mu.Unlock()
		if userID != "" {
			q.rdb.Del(context.Background(), fmt.Sprintf(q.userFmt, userID))
			q.rdb.Del(context.Background(), fmt.Sprintf(q.tokenFmt, token))
		}
		return "", fmt.Errorf("queue: enqueue: %w", err)
	}
	if result == -1 {
		q.mu.Lock()
		delete(q.waiters, token)
		q.mu.Unlock()
		if userID != "" {
			q.rdb.Del(context.Background(), fmt.Sprintf(q.userFmt, userID))
			q.rdb.Del(context.Background(), fmt.Sprintf(q.tokenFmt, token))
		}
		return "", appErr.ErrQueueFull
	}

	// Auto-expiry: use queue lifecycle context so caller context cancellation
	// (e.g. HTTP request done) does not evict the user prematurely.
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		// One-shot goroutine: recover so a panic in Leave cannot crash the
		// process; the dispatcher force-evict remains the fallback cleanup.
		defer func() {
			if rvr := recover(); rvr != nil {
				slog.Error("queue auto-expiry panic recovered",
					"panic", fmt.Sprint(rvr),
					"stack", string(debug.Stack()),
				)
			}
		}()
		timer := time.NewTimer(q.timeout)
		defer timer.Stop()
		select {
		case <-q.ctx.Done():
			return // queue shutting down; listKey tokens recovered by recoverOrphans
		case <-timer.C:
			q.Leave(token)
		}
	}()

	return token, nil
}

// WaitTurn blocks until the token reaches the front of the queue (dispatcher
// signals via entry.ready). It also unblocks on context cancellation or queue close.
func (q *RedisQueue) WaitTurn(ctx context.Context, token Token) error {
	q.mu.Lock()
	entry := q.waiters[token]
	q.mu.Unlock()

	if entry == nil {
		return appErr.ErrQueueTimeout
	}

	select {
	case err := <-entry.ready:
		// nil = your turn; non-nil should not happen via this path with closeCh design.
		return err

	case <-q.closeCh:
		// Queue is closing. Remove our waiter and unblock the dispatcher if it's
		// already waiting on entry.done (it will also see ctx.Done, but be safe).
		q.mu.Lock()
		delete(q.waiters, token)
		q.mu.Unlock()
		entry.doneOnce.Do(func() { close(entry.done) })
		q.rdb.LRem(context.Background(), q.listKey, 0, string(token))
		return appErr.ErrQueueClosed

	case <-ctx.Done():
		// Context cancelled. Remove from waiting list so dispatcher skips us.
		q.mu.Lock()
		delete(q.waiters, token)
		q.mu.Unlock()
		entry.doneOnce.Do(func() { close(entry.done) })
		// Use Background context because caller's ctx is already cancelled.
		q.rdb.LRem(context.Background(), q.listKey, 0, string(token))
		q.cleanupRedisKeys(token)
		return appErr.ErrQueueTimeout
	}
}

// Leave signals that the caller has finished processing and the next token may
// proceed. It is idempotent and safe to call from the auto-expiry goroutine.
func (q *RedisQueue) Leave(token Token) {
	q.mu.Lock()
	entry := q.waiters[token]
	delete(q.waiters, token)
	q.mu.Unlock()

	if entry != nil {
		// Closing done unblocks the dispatcher so it can serve the next token.
		entry.doneOnce.Do(func() { close(entry.done) })
	}
	q.cleanupRedisKeys(token)
}

// Close shuts down the queue. All pending WaitTurn callers unblock via closeCh.
// Blocks until the dispatcher goroutine exits.
func (q *RedisQueue) Close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()

	// Close closeCh exactly once; WaitTurn select cases fire immediately.
	q.closeOnce.Do(func() {
		close(q.closeCh)
	})

	// Cancel the dispatcher context and wait for it to drain.
	q.cancel()
	q.wg.Wait()
}

// dispatch is the background goroutine that serialises queue processing.
// Each iteration runs in dispatchOnce, which recovers panics so the
// dispatcher keeps serving instead of crashing the whole process.
func (q *RedisQueue) dispatch() {
	defer q.wg.Done()

	for {
		if q.dispatchOnce() {
			return
		}
	}
}

// dispatchOnce moves one token from the waiting list to the processing list
// and signals the owning WaitTurn goroutine. BLMOVE atomically moves the
// oldest token (FIFO tail). It returns true when the queue is shutting down.
func (q *RedisQueue) dispatchOnce() (stop bool) {
	var token string
	defer func() {
		if rvr := recover(); rvr != nil {
			slog.Error("queue dispatcher panic recovered",
				"panic", fmt.Sprint(rvr),
				"stack", string(debug.Stack()),
			)
			if token != "" {
				// Best-effort: drop our procKey entry so a recovered panic
				// does not permanently consume queue capacity. Dedup keys are
				// cleaned by Leave via the token's auto-expiry goroutine.
				q.rdb.LRem(context.Background(), q.procKey, 1, token)
			}
		}
	}()

	// BLMove: take from RIGHT (tail/oldest) of list → head of procKey (crash-safe).
	// 1-second timeout so we wake up to check q.ctx.Err() periodically.
	token, err := q.rdb.BLMove(q.ctx, q.listKey, q.procKey, "RIGHT", "LEFT", time.Second).Result()
	if err == redis.Nil {
		// Timeout (list empty); check if shutting down and retry.
		return q.ctx.Err() != nil
	}
	if err != nil {
		if q.ctx.Err() != nil {
			return true
		}
		// Transient Redis error; back off briefly.
		time.Sleep(50 * time.Millisecond)
		return false
	}

	q.mu.Lock()
	entry := q.waiters[Token(token)]
	q.mu.Unlock()

	if entry == nil {
		// Token was abandoned (WaitTurn cancelled before dispatcher got here,
		// or WaitTurn received closeCh signal and already cleaned up).
		q.cleanupRedisKeys(Token(token))
		q.rdb.LRem(context.Background(), q.procKey, 1, token)
		return false
	}

	// Signal the waiter: your turn.
	// entry.ready is buffered(1), so this never blocks.
	entry.ready <- nil

	// Wait for Leave (entry.done closed), a safety timeout, or queue shutdown.
	select {
	case <-entry.done:
		// Normal path: Leave was called by the caller.
	case <-time.After(q.timeout * 3):
		// Safety net: stuck token; force-evict so the queue makes progress.
		q.mu.Lock()
		delete(q.waiters, Token(token))
		q.mu.Unlock()
		q.cleanupRedisKeys(Token(token))
	case <-q.ctx.Done():
		// Queue is closing; abandon this token in procKey for recoverOrphans.
		return true
	}

	// Remove the processed token from the processing list.
	q.rdb.LRem(context.Background(), q.procKey, 1, token)
	return false
}

// cleanupRedisKeys deletes the user dedup key and the token reverse-lookup key.
func (q *RedisQueue) cleanupRedisKeys(token Token) {
	ctx := context.Background()
	userID, err := q.rdb.Get(ctx, fmt.Sprintf(q.tokenFmt, token)).Result()
	if err == nil && userID != "" {
		q.rdb.Del(ctx, fmt.Sprintf(q.userFmt, userID))
	}
	q.rdb.Del(ctx, fmt.Sprintf(q.tokenFmt, token))
}

