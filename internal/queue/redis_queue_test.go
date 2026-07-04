package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	appErr "ticket-system/internal/errors"
)

// newTestRedisQueue creates a RedisQueue backed by an in-process miniredis server.
// The caller must call cleanup() when done.
func newTestRedisQueue(t *testing.T, maxSize int, timeout time.Duration) (Queue, func()) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisQueue(rdb, maxSize, timeout)
	cleanup := func() {
		q.Close()
		rdb.Close()
	}
	return q, cleanup
}

// TestRedisQueue_Enqueue_ReturnsToken verifies Enqueue returns a non-empty token.
func TestRedisQueue_Enqueue_ReturnsToken(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 10, 5*time.Second)
	defer cleanup()

	token, err := q.Enqueue(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token")
	}
}

// TestRedisQueue_Enqueue_Dedup verifies SETNX prevents the same user from
// entering the queue twice.
func TestRedisQueue_Enqueue_Dedup(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 10, 5*time.Second)
	defer cleanup()

	ctx := context.Background()
	_, err := q.Enqueue(ctx, "user-42")
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}

	_, err = q.Enqueue(ctx, "user-42")
	if !errors.Is(err, appErr.ErrAlreadyInQueue) {
		t.Fatalf("expected ErrAlreadyInQueue, got %v", err)
	}
}

// TestRedisQueue_Enqueue_MaxSize verifies ErrQueueFull when capacity is reached.
func TestRedisQueue_Enqueue_MaxSize(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 1, 5*time.Second)
	defer cleanup()

	ctx := context.Background()
	_, err := q.Enqueue(ctx, "user-1")
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}

	_, err = q.Enqueue(ctx, "user-2")
	if !errors.Is(err, appErr.ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull, got %v", err)
	}
}

// TestRedisQueue_Enqueue_ConcurrentMaxSize verifies the atomic Lua script prevents
// TOCTOU races: concurrent Enqueue calls never exceed maxSize.
func TestRedisQueue_Enqueue_ConcurrentMaxSize(t *testing.T) {
	const maxSize = 3
	const goroutines = 10
	q, cleanup := newTestRedisQueue(t, maxSize, 10*time.Second)
	defer cleanup()

	ctx := context.Background()

	var (
		mu      sync.Mutex
		success int
		wg      sync.WaitGroup
	)

	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			_, err := q.Enqueue(ctx, fmt.Sprintf("user-%d", id))
			if err == nil {
				mu.Lock()
				success++
				mu.Unlock()
			} else if !errors.Is(err, appErr.ErrQueueFull) && !errors.Is(err, appErr.ErrAlreadyInQueue) {
				t.Errorf("unexpected error from goroutine %d: %v", id, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if success != maxSize {
		t.Fatalf("expected exactly %d successful enqueues, got %d", maxSize, success)
	}
}

// TestRedisQueue_Enqueue_Closed verifies ErrQueueClosed is returned after Close().
func TestRedisQueue_Enqueue_Closed(t *testing.T) {
	q, _ := newTestRedisQueue(t, 10, 5*time.Second)
	q.Close()

	_, err := q.Enqueue(context.Background(), "user-1")
	if !errors.Is(err, appErr.ErrQueueClosed) {
		t.Fatalf("expected ErrQueueClosed, got %v", err)
	}
}

// TestRedisQueue_WaitTurn_Success verifies a single token reaches the front
// and WaitTurn returns nil.
func TestRedisQueue_WaitTurn_Success(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 10, 5*time.Second)
	defer cleanup()

	token, err := q.Enqueue(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- q.WaitTurn(context.Background(), token) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitTurn did not return within timeout")
	}
}

// TestRedisQueue_WaitTurn_TokenNotFound returns ErrQueueTimeout for an unknown token.
func TestRedisQueue_WaitTurn_TokenNotFound(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 10, 5*time.Second)
	defer cleanup()

	err := q.WaitTurn(context.Background(), Token("does-not-exist"))
	if !errors.Is(err, appErr.ErrQueueTimeout) {
		t.Fatalf("expected ErrQueueTimeout, got %v", err)
	}
}

// TestRedisQueue_FIFO_Order verifies tokens are served in FIFO order.
// Tokens enqueued first must be served first.
func TestRedisQueue_FIFO_Order(t *testing.T) {
	const n = 3
	q, cleanup := newTestRedisQueue(t, n+1, 10*time.Second)
	defer cleanup()

	ctx := context.Background()
	tokens := make([]Token, n)

	// Enqueue sequentially to guarantee order.
	for i := range tokens {
		tok, err := q.Enqueue(ctx, fmt.Sprintf("user-%d", i))
		if err != nil {
			t.Fatalf("enqueue[%d]: %v", i, err)
		}
		tokens[i] = tok
	}

	var mu sync.Mutex
	var order []int

	var wg sync.WaitGroup
	for i, tok := range tokens {
		wg.Add(1)
		go func(idx int, t Token) {
			defer wg.Done()
			if err := q.WaitTurn(ctx, t); err != nil {
				return
			}
			mu.Lock()
			order = append(order, idx)
			mu.Unlock()
			q.Leave(t)
		}(i, tok)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("FIFO test timed out")
	}

	// Verify FIFO order.
	if len(order) != n {
		t.Fatalf("expected %d entries in order, got %d", n, len(order))
	}
	for i, v := range order {
		if v != i {
			t.Fatalf("FIFO violated: got order %v, want 0,1,2,...", order)
		}
	}
}

// TestRedisQueue_WaitTurn_ContextCancel verifies context cancellation unblocks WaitTurn.
func TestRedisQueue_WaitTurn_ContextCancel(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 10, 5*time.Second)
	defer cleanup()

	ctx := context.Background()

	// Blocker at front.
	_, err := q.Enqueue(ctx, "blocker")
	if err != nil {
		t.Fatalf("blocker enqueue: %v", err)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	token, err := q.Enqueue(cancelCtx, "user-2")
	if err != nil {
		t.Fatalf("token enqueue: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- q.WaitTurn(cancelCtx, token) }()

	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error after context cancel, got nil")
		}
	case <-time.After(time.Second):
		t.Fatal("WaitTurn did not unblock after context cancel")
	}
}

// TestRedisQueue_Leave_UnlocksNext verifies Leave signals the next waiter.
func TestRedisQueue_Leave_UnlocksNext(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 10, 5*time.Second)
	defer cleanup()

	ctx := context.Background()

	first, err := q.Enqueue(ctx, "user-1")
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	second, err := q.Enqueue(ctx, "user-2")
	if err != nil {
		t.Fatalf("second enqueue: %v", err)
	}

	// First gets its turn.
	firstDone := make(chan error, 1)
	go func() { firstDone <- q.WaitTurn(ctx, first) }()

	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first WaitTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first WaitTurn timed out")
	}

	// Second is waiting.
	secondDone := make(chan error, 1)
	go func() { secondDone <- q.WaitTurn(ctx, second) }()

	// Should not proceed yet.
	select {
	case <-secondDone:
		t.Fatal("second should still be blocked")
	case <-time.After(30 * time.Millisecond):
		// expected
	}

	// First leaves → second should unblock.
	q.Leave(first)

	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second WaitTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second WaitTurn did not unblock after Leave()")
	}
}

// TestRedisQueue_Close_UnblocksAll verifies Close() sends ErrQueueClosed to all waiters.
func TestRedisQueue_Close_UnblocksAll(t *testing.T) {
	const n = 3
	q, _ := newTestRedisQueue(t, n+1, 10*time.Second)

	ctx := context.Background()
	tokens := make([]Token, n+1)

	for i := range tokens {
		tok, err := q.Enqueue(ctx, fmt.Sprintf("user-%d", i))
		if err != nil {
			t.Fatalf("enqueue[%d]: %v", i, err)
		}
		tokens[i] = tok
	}

	// All tokens except the first are waiting.
	errs := make(chan error, n)
	for _, tok := range tokens[1:] {
		go func(t Token) {
			errs <- q.WaitTurn(ctx, t)
		}(tok)
	}

	time.Sleep(30 * time.Millisecond)
	q.Close()

	timeout := time.After(2 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case err := <-errs:
			if !errors.Is(err, appErr.ErrQueueClosed) && !errors.Is(err, appErr.ErrQueueTimeout) {
				t.Errorf("goroutine[%d]: unexpected error %v", i, err)
			}
		case <-timeout:
			t.Fatalf("timed out waiting for goroutine[%d] to unblock", i)
		}
	}
}

// TestRedisQueue_CrashRecovery verifies that tokens left in the processing list
// from a prior crash are cleaned up when a new RedisQueue is created.
func TestRedisQueue_CrashRecovery(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()

	// Simulate a crash: manually insert a token into the processing list
	// and its associated lookup keys (as if a prior instance left them behind).
	orphanToken := "orphaned-token-abc"
	orphanUserID := "user-crashed"
	rdb.LPush(ctx, "ticket:queue:processing", orphanToken)
	rdb.Set(ctx, fmt.Sprintf("ticket:queue:token:%s", orphanToken), orphanUserID, 5*time.Minute)
	rdb.Set(ctx, fmt.Sprintf("ticket:queue:user:%s", orphanUserID), orphanToken, 5*time.Minute)

	// Creating a new RedisQueue should trigger recoverOrphans().
	q := NewRedisQueue(rdb, 10, 5*time.Second)
	defer q.Close()

	// Give recoverOrphans a moment (it runs synchronously before dispatcher starts).
	time.Sleep(10 * time.Millisecond)

	// Orphaned keys must be cleaned up.
	if n, _ := rdb.LLen(ctx, "ticket:queue:processing").Result(); n != 0 {
		t.Fatalf("expected processing list to be empty after recovery, got %d entries", n)
	}
	if _, err := rdb.Get(ctx, fmt.Sprintf("ticket:queue:token:%s", orphanToken)).Result(); err != redis.Nil {
		t.Fatal("expected orphaned token key to be deleted")
	}
	if _, err := rdb.Get(ctx, fmt.Sprintf("ticket:queue:user:%s", orphanUserID)).Result(); err != redis.Nil {
		t.Fatal("expected orphaned user key to be deleted")
	}
}

// TestRedisQueue_CrashRecovery_MultipleOrphans verifies that all orphaned tokens
// (not just the first) are cleaned up when multiple are left in the processing list.
func TestRedisQueue_CrashRecovery_MultipleOrphans(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()

	type orphan struct {
		token  string
		userID string
	}
	orphans := []orphan{
		{"orphan-token-1", "user-crash-1"},
		{"orphan-token-2", "user-crash-2"},
		{"orphan-token-3", "user-crash-3"},
	}
	for _, o := range orphans {
		rdb.LPush(ctx, "ticket:queue:processing", o.token)
		rdb.Set(ctx, fmt.Sprintf("ticket:queue:token:%s", o.token), o.userID, 5*time.Minute)
		rdb.Set(ctx, fmt.Sprintf("ticket:queue:user:%s", o.userID), o.token, 5*time.Minute)
	}

	q := NewRedisQueue(rdb, 10, 5*time.Second)
	defer q.Close()

	if n, _ := rdb.LLen(ctx, "ticket:queue:processing").Result(); n != 0 {
		t.Fatalf("expected processing list empty after recovery, got %d", n)
	}
	for _, o := range orphans {
		if _, err := rdb.Get(ctx, fmt.Sprintf("ticket:queue:token:%s", o.token)).Result(); err != redis.Nil {
			t.Errorf("expected token key %s deleted, got err=%v", o.token, err)
		}
		if _, err := rdb.Get(ctx, fmt.Sprintf("ticket:queue:user:%s", o.userID)).Result(); err != redis.Nil {
			t.Errorf("expected user key %s deleted, got err=%v", o.userID, err)
		}
	}
}

// TestRedisQueue_CrashRecovery_UserCanReenqueue verifies that after crash recovery
// frees the dedup slot, the affected user can successfully enqueue and use the queue.
func TestRedisQueue_CrashRecovery_UserCanReenqueue(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()

	orphanToken := "orphan-token-requeue"
	orphanUserID := "user-requeue"
	rdb.LPush(ctx, "ticket:queue:processing", orphanToken)
	rdb.Set(ctx, fmt.Sprintf("ticket:queue:token:%s", orphanToken), orphanUserID, 5*time.Minute)
	rdb.Set(ctx, fmt.Sprintf("ticket:queue:user:%s", orphanUserID), orphanToken, 5*time.Minute)

	q := NewRedisQueue(rdb, 10, 5*time.Second)
	defer q.Close()

	// Dedup slot must be freed: same user can enqueue again without ErrAlreadyInQueue.
	token, err := q.Enqueue(ctx, orphanUserID)
	if err != nil {
		t.Fatalf("expected re-enqueue to succeed, got %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- q.WaitTurn(ctx, token) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WaitTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitTurn did not return within timeout")
	}
	q.Leave(token)
}

// TestRedisQueue_CrashRecovery_PartialKeys verifies graceful handling when the
// token reverse-lookup key is missing (crash before Set completed).
func TestRedisQueue_CrashRecovery_PartialKeys(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()

	// Only inject the processing list entry; omit the token→userID reverse-lookup key.
	orphanToken := "orphan-token-partial"
	rdb.LPush(ctx, "ticket:queue:processing", orphanToken)

	// Must not panic.
	q := NewRedisQueue(rdb, 10, 5*time.Second)
	defer q.Close()

	if n, _ := rdb.LLen(ctx, "ticket:queue:processing").Result(); n != 0 {
		t.Fatalf("expected processing list empty after recovery, got %d", n)
	}
}

// TestRedisQueue_CrashRecovery_OrphansDoNotBlockCapacity verifies that orphaned
// tokens in the processing list do not count against maxSize after recovery.
func TestRedisQueue_CrashRecovery_OrphansDoNotBlockCapacity(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()
	const maxSize = 2

	// Fill the processing list with orphans equal to maxSize.
	for i := 0; i < maxSize; i++ {
		rdb.LPush(ctx, "ticket:queue:processing", fmt.Sprintf("orphan-cap-%d", i))
	}

	q := NewRedisQueue(rdb, maxSize, 5*time.Second)
	defer q.Close()

	// After recovery both slots must be available.
	for i := 0; i < maxSize; i++ {
		_, err := q.Enqueue(ctx, fmt.Sprintf("user-cap-%d", i))
		if err != nil {
			t.Fatalf("enqueue[%d] after recovery: %v (capacity blocked by orphans?)", i, err)
		}
	}
}

// TestRedisQueue_Enqueue_FailsWhenRedisDown verifies Enqueue returns a wrapped
// (non-sentinel) error immediately when Redis is unavailable.
func TestRedisQueue_Enqueue_FailsWhenRedisDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisQueue(rdb, 10, 5*time.Second)
	defer func() {
		mr.SetError("") // ensure Redis is accessible before Close
		q.Close()
		rdb.Close()
	}()

	mr.SetError("ERR connection refused")

	_, err := q.Enqueue(context.Background(), "user-down")
	if err == nil {
		t.Fatal("expected error when Redis is down, got nil")
	}
	if errors.Is(err, appErr.ErrQueueFull) ||
		errors.Is(err, appErr.ErrQueueClosed) ||
		errors.Is(err, appErr.ErrQueueTimeout) ||
		errors.Is(err, appErr.ErrAlreadyInQueue) {
		t.Fatalf("expected a raw Redis error, got sentinel: %v", err)
	}
}

// TestRedisQueue_WaitTurn_TimesOutWhenRedisDown verifies that when Redis goes down
// after a successful enqueue, WaitTurn returns ErrQueueTimeout when the caller's
// context deadline fires (not a raw context error).
func TestRedisQueue_WaitTurn_TimesOutWhenRedisDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisQueue(rdb, 10, 10*time.Second)
	defer func() {
		mr.SetError("")
		q.Close()
		rdb.Close()
	}()

	ctx := context.Background()

	// Blocker holds the dispatcher in its entry.done select.
	blockerToken, err := q.Enqueue(ctx, "blocker")
	if err != nil {
		t.Fatalf("blocker enqueue: %v", err)
	}
	blockerTurn := make(chan error, 1)
	go func() { blockerTurn <- q.WaitTurn(ctx, blockerToken) }()
	select {
	case err := <-blockerTurn:
		if err != nil {
			t.Fatalf("blocker WaitTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocker WaitTurn timed out")
	}
	// Dispatcher is now blocking on blocker's entry.done; victim token queued.
	victimToken, err := q.Enqueue(ctx, "victim-timeout")
	if err != nil {
		t.Fatalf("victim enqueue: %v", err)
	}

	mr.SetError("ERR connection refused")

	shortCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()

	err = q.WaitTurn(shortCtx, victimToken)
	if !errors.Is(err, appErr.ErrQueueTimeout) {
		t.Fatalf("expected ErrQueueTimeout, got %v", err)
	}
}

// TestRedisQueue_DispatcherRecoversAfterRedisOutage verifies that the dispatcher
// automatically resumes after a transient Redis outage without requiring a restart.
func TestRedisQueue_DispatcherRecoversAfterRedisOutage(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisQueue(rdb, 10, 10*time.Second)
	defer func() {
		mr.SetError("")
		q.Close()
		rdb.Close()
	}()

	ctx := context.Background()

	// Blocker holds the dispatcher.
	blockerToken, err := q.Enqueue(ctx, "blocker-recover")
	if err != nil {
		t.Fatalf("blocker enqueue: %v", err)
	}
	blockerTurn := make(chan error, 1)
	go func() { blockerTurn <- q.WaitTurn(ctx, blockerToken) }()
	select {
	case err := <-blockerTurn:
		if err != nil {
			t.Fatalf("blocker WaitTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocker WaitTurn timed out")
	}

	victimToken, err := q.Enqueue(ctx, "victim-recover")
	if err != nil {
		t.Fatalf("victim enqueue: %v", err)
	}

	mr.SetError("ERR connection refused")

	// WaitTurn with a long deadline — must NOT time out during the test.
	victimDone := make(chan error, 1)
	go func() { victimDone <- q.WaitTurn(ctx, victimToken) }()

	// Confirm victim is still blocked after 100ms.
	select {
	case err := <-victimDone:
		t.Fatalf("victim should still be blocked, but got: %v", err)
	case <-time.After(100 * time.Millisecond):
		// expected
	}

	// Restore Redis, then release the blocker.
	mr.SetError("")
	q.Leave(blockerToken)

	// Dispatcher should recover within one BLMOVE timeout (~1s) + 50ms backoff.
	select {
	case err := <-victimDone:
		if err != nil {
			t.Fatalf("expected nil after Redis recovery, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("victim WaitTurn did not unblock after Redis recovery")
	}
	q.Leave(victimToken)
}

// TestRedisQueue_LeaveCleanupFailure_UserUnblockedAfterTTL verifies that when
// Leave's Redis cleanup fails (keys not deleted), the dedup key eventually expires
// via its TTL, allowing the user to re-enqueue.
func TestRedisQueue_LeaveCleanupFailure_UserUnblockedAfterTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	// 5s timeout → dedup key TTL is 5s. Auto-expiry goroutine fires after 5s real
	// time, which is well beyond this test's execution window.
	q := NewRedisQueue(rdb, 10, 5*time.Second)
	defer func() {
		mr.SetError("")
		q.Close()
		rdb.Close()
	}()

	ctx := context.Background()

	token, err := q.Enqueue(ctx, "user-sticky")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	turnDone := make(chan error, 1)
	go func() { turnDone <- q.WaitTurn(ctx, token) }()
	select {
	case err := <-turnDone:
		if err != nil {
			t.Fatalf("WaitTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitTurn timed out")
	}

	// Inject failure so Leave cannot clean up Redis keys.
	mr.SetError("ERR connection refused")
	q.Leave(token)
	mr.SetError("")

	// Dedup key still exists; same user must be rejected.
	_, err = q.Enqueue(ctx, "user-sticky")
	if !errors.Is(err, appErr.ErrAlreadyInQueue) {
		t.Fatalf("expected ErrAlreadyInQueue while dedup key exists, got %v", err)
	}

	// Fast-forward past the TTL to expire the dedup key.
	mr.FastForward(6 * time.Second)

	// User can now re-enqueue successfully.
	_, err = q.Enqueue(ctx, "user-sticky")
	if err != nil {
		t.Fatalf("expected re-enqueue to succeed after TTL expiry, got %v", err)
	}
}

// TestRedisQueue_Dedup_ReleasedAfterLeave verifies the dedup slot is freed after Leave,
// allowing the same user to re-enqueue.
func TestRedisQueue_Dedup_ReleasedAfterLeave(t *testing.T) {
	q, cleanup := newTestRedisQueue(t, 10, 5*time.Second)
	defer cleanup()

	ctx := context.Background()

	token, err := q.Enqueue(ctx, "user-1")
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}

	// Get turn and leave.
	done := make(chan error, 1)
	go func() { done <- q.WaitTurn(ctx, token) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WaitTurn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitTurn timed out")
	}
	q.Leave(token)

	// Small delay for cleanup to propagate.
	time.Sleep(20 * time.Millisecond)

	// Same user can enqueue again.
	_, err = q.Enqueue(ctx, "user-1")
	if err != nil {
		t.Fatalf("re-enqueue after Leave: %v", err)
	}
}

// syncBuffer is a goroutine-safe bytes.Buffer for capturing log output
// written from the dispatcher goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRedisQueue_DispatcherRecoversFromPanic verifies the R-04 acceptance
// criterion: a panic inside the dispatcher loop is recovered, logged, and the
// dispatcher keeps serving subsequent tokens. The panic is injected by
// planting a waiter whose ready channel is already closed — the dispatcher's
// `entry.ready <- nil` send then panics deterministically.
func TestRedisQueue_DispatcherRecoversFromPanic(t *testing.T) {
	// Capture slog.Default output: the dispatcher has no logger field and
	// logs through the process-wide default (main.go calls slog.SetDefault).
	var logBuf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	q, cleanup := newTestRedisQueue(t, 10, 2*time.Second)
	defer cleanup()
	rq := q.(*RedisQueue)

	// Poisoned waiter, planted before the real user so FIFO order guarantees
	// the dispatcher hits the panic first.
	poison := Token("poison-token")
	entry := &waitEntry{ready: make(chan error, 1), done: make(chan struct{})}
	close(entry.ready)
	rq.mu.Lock()
	rq.waiters[poison] = entry
	rq.mu.Unlock()
	if err := rq.rdb.LPush(context.Background(), rq.listKey, string(poison)).Err(); err != nil {
		t.Fatalf("lpush poison: %v", err)
	}

	// The dispatcher must survive the panic and serve the next user.
	ctx, cancelCtx := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCtx()
	token, err := q.Enqueue(ctx, "user-after-panic")
	if err != nil {
		t.Fatalf("enqueue after panic: %v", err)
	}
	if err := q.WaitTurn(ctx, token); err != nil {
		t.Fatalf("expected WaitTurn to succeed after dispatcher panic, got %v", err)
	}
	q.Leave(token)

	if !strings.Contains(logBuf.String(), "queue dispatcher panic recovered") {
		t.Fatalf("expected dispatcher panic log, got: %s", logBuf.String())
	}

	// The recover path drops the poisoned token from the processing list so a
	// recovered panic does not permanently consume queue capacity. The served
	// token's LRem runs concurrently with this check, so poll briefly.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if n := rq.rdb.LLen(context.Background(), rq.procKey).Val(); n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected empty processing list, got %d entries",
				rq.rdb.LLen(context.Background(), rq.procKey).Val())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
