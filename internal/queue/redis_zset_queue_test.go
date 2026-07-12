package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"go.uber.org/goleak"

	appErr "ticket-system/internal/errors"
)

// newTestZSetQueue creates a RedisZSetQueue backed by an in-process miniredis
// server. The caller must call cleanup() when done.
func newTestZSetQueue(t testing.TB, maxSize, admissionWindow int, waitLeaseTTL, processingSlotTTL time.Duration) (Queue, func()) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisZSetQueue(rdb, maxSize, admissionWindow, waitLeaseTTL, processingSlotTTL)
	cleanup := func() {
		q.Close()
		rdb.Close()
	}
	return q, cleanup
}

// TestRedisZSetQueue_Enqueue_ReturnsToken verifies Enqueue returns a non-empty token.
func TestRedisZSetQueue_Enqueue_ReturnsToken(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 10, 5, 5*time.Second, 5*time.Second)
	defer cleanup()

	token, err := q.Enqueue(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token")
	}
}

// TestRedisZSetQueue_Enqueue_Dedup verifies SETNX prevents the same user from
// entering the queue twice.
func TestRedisZSetQueue_Enqueue_Dedup(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 10, 5, 5*time.Second, 5*time.Second)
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

// TestRedisZSetQueue_Enqueue_MaxSize verifies ErrQueueFull when capacity is reached.
func TestRedisZSetQueue_Enqueue_MaxSize(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 1, 5, 5*time.Second, 5*time.Second)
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

// TestRedisZSetQueue_Enqueue_ConcurrentMaxSize verifies the atomic Lua script
// prevents TOCTOU races: concurrent Enqueue calls never exceed maxSize.
func TestRedisZSetQueue_Enqueue_ConcurrentMaxSize(t *testing.T) {
	const maxSize = 3
	const goroutines = 10
	q, cleanup := newTestZSetQueue(t, maxSize, 5, 10*time.Second, 10*time.Second)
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

// TestRedisZSetQueue_Enqueue_Closed verifies ErrQueueClosed is returned after Close().
func TestRedisZSetQueue_Enqueue_Closed(t *testing.T) {
	q, _ := newTestZSetQueue(t, 10, 5, 5*time.Second, 5*time.Second)
	q.Close()

	_, err := q.Enqueue(context.Background(), "user-1")
	if !errors.Is(err, appErr.ErrQueueClosed) {
		t.Fatalf("expected ErrQueueClosed, got %v", err)
	}
}

// TestRedisZSetQueue_WaitTurn_Success verifies a single token is admitted and
// WaitTurn returns nil.
func TestRedisZSetQueue_WaitTurn_Success(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 10, 5, 5*time.Second, 5*time.Second)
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

// TestRedisZSetQueue_WaitTurn_TokenNotFound returns ErrQueueTimeout for an
// unknown token (not in the waiting set nor the processing set).
func TestRedisZSetQueue_WaitTurn_TokenNotFound(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 10, 5, 5*time.Second, 5*time.Second)
	defer cleanup()

	err := q.WaitTurn(context.Background(), Token("does-not-exist"))
	if !errors.Is(err, appErr.ErrQueueTimeout) {
		t.Fatalf("expected ErrQueueTimeout, got %v", err)
	}
}

// TestRedisZSetQueue_FIFO_Order verifies tokens are served in FIFO order under
// the degenerate admissionWindow=1 case (strict one-at-a-time admission,
// matching the old dispatcher's semantics). W>1 does not guarantee a strict
// global order -- that relaxation is an intentional trade-off, not tested here.
func TestRedisZSetQueue_FIFO_Order(t *testing.T) {
	const n = 3
	q, cleanup := newTestZSetQueue(t, n+1, 1, 10*time.Second, 10*time.Second)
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

	if len(order) != n {
		t.Fatalf("expected %d entries in order, got %d", n, len(order))
	}
	for i, v := range order {
		if v != i {
			t.Fatalf("FIFO violated: got order %v, want 0,1,2,...", order)
		}
	}
}

// TestRedisZSetQueue_WaitTurn_ContextCancel verifies context cancellation
// unblocks WaitTurn. Uses admissionWindow=1 with a "blocker" token that never
// calls WaitTurn (so it never leaves rank 0), guaranteeing the victim token
// stays genuinely waiting until cancellation -- otherwise a wide admission
// window could admit it before cancel() ever fires.
func TestRedisZSetQueue_WaitTurn_ContextCancel(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 10, 1, 5*time.Second, 5*time.Second)
	defer cleanup()

	ctx := context.Background()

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

// TestRedisZSetQueue_Leave_UnlocksNext verifies Leave frees the processing
// slot so the next-ranked waiter can be admitted. Uses admissionWindow=1 so
// the second token is provably blocked by the occupied slot, not merely by
// rank.
func TestRedisZSetQueue_Leave_UnlocksNext(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 10, 1, 5*time.Second, 5*time.Second)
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

	secondDone := make(chan error, 1)
	go func() { secondDone <- q.WaitTurn(ctx, second) }()

	select {
	case <-secondDone:
		t.Fatal("second should still be blocked: the one processing slot is occupied")
	case <-time.After(30 * time.Millisecond):
		// expected
	}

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

// TestRedisZSetQueue_Close_UnblocksAll verifies Close() unblocks all waiters
// with ErrQueueClosed. Uses admissionWindow=1 with tokens[0] never calling
// WaitTurn, so tokens[1:] are provably still waiting (rank never below the
// window) when Close() fires.
func TestRedisZSetQueue_Close_UnblocksAll(t *testing.T) {
	const n = 3
	q, _ := newTestZSetQueue(t, n+1, 1, 10*time.Second, 10*time.Second)

	ctx := context.Background()
	tokens := make([]Token, n+1)

	for i := range tokens {
		tok, err := q.Enqueue(ctx, fmt.Sprintf("user-%d", i))
		if err != nil {
			t.Fatalf("enqueue[%d]: %v", i, err)
		}
		tokens[i] = tok
	}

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

// TestRedisZSetQueue_StaleProcessingEntry_SelfExpires verifies a processing
// entry left behind by a crashed holder (no Leave ever called) is lazily
// evicted by score once its slot TTL has elapsed -- replacing recoverOrphans.
func TestRedisZSetQueue_StaleProcessingEntry_SelfExpires(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()
	const processingSlotTTL = 5 * time.Second

	staleScore := float64(time.Now().Add(-processingSlotTTL - time.Second).UnixMilli())
	if err := rdb.ZAdd(ctx, "ticket:queue:v2:processing", redis.Z{Score: staleScore, Member: "stale-token"}).Err(); err != nil {
		t.Fatalf("seed stale processing entry: %v", err)
	}

	q := NewRedisZSetQueue(rdb, 10, 5, 5*time.Second, processingSlotTTL)
	defer q.Close()

	token, err := q.Enqueue(ctx, "user-after-crash")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if n, _ := rdb.ZCard(ctx, "ticket:queue:v2:processing").Result(); n != 0 {
		t.Fatalf("expected stale processing entry to be expired, got %d remaining", n)
	}

	if err := q.WaitTurn(ctx, token); err != nil {
		t.Fatalf("expected admission to succeed, got %v", err)
	}
	q.Leave(token)
}

// TestRedisZSetQueue_StaleProcessingEntries_MultipleSelfExpire verifies all
// stale processing entries (not just the first) are lazily evicted, not just one.
func TestRedisZSetQueue_StaleProcessingEntries_MultipleSelfExpire(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()
	const processingSlotTTL = 5 * time.Second

	staleScore := float64(time.Now().Add(-processingSlotTTL - time.Second).UnixMilli())
	for i := 0; i < 3; i++ {
		member := fmt.Sprintf("stale-token-%d", i)
		if err := rdb.ZAdd(ctx, "ticket:queue:v2:processing", redis.Z{Score: staleScore, Member: member}).Err(); err != nil {
			t.Fatalf("seed stale processing entry %d: %v", i, err)
		}
	}

	q := NewRedisZSetQueue(rdb, 10, 5, 5*time.Second, processingSlotTTL)
	defer q.Close()

	if _, err := q.Enqueue(ctx, "user-after-crash"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if n, _ := rdb.ZCard(ctx, "ticket:queue:v2:processing").Result(); n != 0 {
		t.Fatalf("expected all stale processing entries expired, got %d remaining", n)
	}
}

// TestRedisZSetQueue_StaleProcessingEntries_DoNotBlockCapacity verifies that
// stale processing entries filling maxSize do not permanently consume
// capacity: the lazy expiry in zsetEnqueueScript runs before the capacity check.
func TestRedisZSetQueue_StaleProcessingEntries_DoNotBlockCapacity(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()
	const maxSize = 2
	const processingSlotTTL = 5 * time.Second

	staleScore := float64(time.Now().Add(-processingSlotTTL - time.Second).UnixMilli())
	for i := 0; i < maxSize; i++ {
		member := fmt.Sprintf("stale-cap-%d", i)
		if err := rdb.ZAdd(ctx, "ticket:queue:v2:processing", redis.Z{Score: staleScore, Member: member}).Err(); err != nil {
			t.Fatalf("seed stale entry %d: %v", i, err)
		}
	}

	q := NewRedisZSetQueue(rdb, maxSize, 5, 5*time.Second, processingSlotTTL)
	defer q.Close()

	for i := 0; i < maxSize; i++ {
		_, err := q.Enqueue(ctx, fmt.Sprintf("user-cap-%d", i))
		if err != nil {
			t.Fatalf("enqueue[%d] after stale entries should have expired: %v (capacity blocked?)", i, err)
		}
	}
}

// TestRedisZSetQueue_DeadWaitingEntry_GCedByOthersAdmissionAttempt verifies a
// waiting entry whose owner crashed before ever calling WaitTurn (so its
// liveness/reverse-lookup key never existed or already expired) is garbage
// collected by a DIFFERENT, live caller's admission attempt -- and that the
// live caller is not starved behind the phantom entry.
func TestRedisZSetQueue_DeadWaitingEntry_GCedByOthersAdmissionAttempt(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	ctx := context.Background()

	// Score 0 guarantees this phantom ranks strictly ahead of any real token,
	// whose score comes from a seq counter starting at 1 -- avoiding a score
	// tie (and its lexicographic tiebreak) with the real token below.
	if err := rdb.ZAdd(ctx, "ticket:queue:v2:z", redis.Z{Score: 0, Member: "dead-token"}).Err(); err != nil {
		t.Fatalf("seed dead waiting entry: %v", err)
	}

	q := NewRedisZSetQueue(rdb, 10, 1, 5*time.Second, 5*time.Second)
	defer q.Close()

	token, err := q.Enqueue(ctx, "user-real")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- q.WaitTurn(ctx, token) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected the real user to be admitted despite the dead entry ahead of it, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("real user starved behind a dead waiting entry")
	}
	q.Leave(token)

	if n, _ := rdb.ZCard(ctx, "ticket:queue:v2:z").Result(); n != 0 {
		t.Fatalf("expected dead entry to be GC'd from the waiting set, got %d remaining", n)
	}
}

// TestRedisZSetQueue_EnqueuedButWaitTurnNeverCalled_LeaseExpires verifies a
// token that is enqueued but for which WaitTurn is never called (so its
// liveness lease is never refreshed) becomes GC-able once the lease expires,
// and that the abandoned user's dedup slot frees up for re-enqueue.
func TestRedisZSetQueue_EnqueuedButWaitTurnNeverCalled_LeaseExpires(t *testing.T) {
	const waitLeaseTTL = 2 * time.Second
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisZSetQueue(rdb, 10, 5, waitLeaseTTL, 5*time.Second)
	defer func() {
		q.Close()
		rdb.Close()
	}()

	ctx := context.Background()

	if _, err := q.Enqueue(ctx, "user-abandoned"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// WaitTurn is deliberately never called for this token.

	mr.FastForward(waitLeaseTTL + time.Second)

	token, err := q.Enqueue(ctx, "user-live")
	if err != nil {
		t.Fatalf("live enqueue: %v", err)
	}
	if err := q.WaitTurn(ctx, token); err != nil {
		t.Fatalf("expected live user to be admitted, got %v", err)
	}
	q.Leave(token)

	if n, _ := rdb.ZCard(ctx, "ticket:queue:v2:z").Result(); n != 0 {
		t.Fatalf("expected abandoned entry to be GC'd, got %d remaining in waiting set", n)
	}

	_, err = q.Enqueue(ctx, "user-abandoned")
	if err != nil {
		t.Fatalf("expected re-enqueue to succeed after lease expiry, got %v", err)
	}
}

// TestRedisZSetQueue_AdmissionWindow_HardConcurrencyCap verifies that no more
// than admissionWindow tokens are ever concurrently admitted, even when many
// tokens race to poll at once and admitted holders are slow to Leave. This is
// the direct regression test for the fix over a naive "rank < W only" check,
// which does not bound concurrency on its own.
func TestRedisZSetQueue_AdmissionWindow_HardConcurrencyCap(t *testing.T) {
	const window = 2
	const n = 6
	q, cleanup := newTestZSetQueue(t, n+1, window, 5*time.Second, 5*time.Second)
	defer cleanup()

	ctx := context.Background()
	tokens := make([]Token, n)
	for i := range tokens {
		tok, err := q.Enqueue(ctx, fmt.Sprintf("user-cap-%d", i))
		if err != nil {
			t.Fatalf("enqueue[%d]: %v", i, err)
		}
		tokens[i] = tok
	}

	type interval struct {
		admit, leave time.Time
	}
	intervals := make([]interval, n)
	var mu sync.Mutex
	var wg sync.WaitGroup

	for i, tok := range tokens {
		wg.Add(1)
		go func(idx int, token Token) {
			defer wg.Done()
			if err := q.WaitTurn(ctx, token); err != nil {
				t.Errorf("WaitTurn[%d]: %v", idx, err)
				return
			}
			admitTime := time.Now()
			// Hold the slot open briefly so overlapping admissions are
			// actually exercised by the sweep-line check below.
			time.Sleep(50 * time.Millisecond)
			leaveTime := time.Now()
			q.Leave(token)

			mu.Lock()
			intervals[idx] = interval{admit: admitTime, leave: leaveTime}
			mu.Unlock()
		}(i, tok)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("hard concurrency cap test timed out")
	}

	// Sweep-line: at every admission timestamp, count how many intervals were
	// open (admit <= t < leave); the maximum overlap must occur right after
	// some interval's start, so checking at each start time suffices.
	for i, a := range intervals {
		open := 0
		for _, b := range intervals {
			if !b.admit.After(a.admit) && b.leave.After(a.admit) {
				open++
			}
		}
		if open > window {
			t.Fatalf("interval %d: observed %d concurrently admitted, want <= %d", i, open, window)
		}
	}
}

// TestRedisZSetQueue_PollInterval_AdaptiveByRank is a white-box boundary test
// of nextPollInterval's rank-tiered schedule.
func TestRedisZSetQueue_PollInterval_AdaptiveByRank(t *testing.T) {
	const window = 8

	if got := nextPollInterval(-1, window); got != 2*time.Second {
		t.Errorf("rank -1 (unknown): got %v, want 2s", got)
	}
	if got := nextPollInterval(0, window); got != 100*time.Millisecond {
		t.Errorf("rank 0: got %v, want 100ms", got)
	}
	if got := nextPollInterval(int64(window)*2-1, window); got != 100*time.Millisecond {
		t.Errorf("rank window*2-1: got %v, want 100ms", got)
	}
	if got := nextPollInterval(int64(window)*2, window); got != 300*time.Millisecond {
		t.Errorf("rank window*2: got %v, want 300ms", got)
	}
	if got := nextPollInterval(99, window); got != 300*time.Millisecond {
		t.Errorf("rank 99: got %v, want 300ms", got)
	}
	if got := nextPollInterval(100, window); got != time.Second {
		t.Errorf("rank 100: got %v, want 1s", got)
	}
	if got := nextPollInterval(999, window); got != time.Second {
		t.Errorf("rank 999: got %v, want 1s", got)
	}
	if got := nextPollInterval(1000, window); got != 2*time.Second {
		t.Errorf("rank 1000: got %v, want 2s", got)
	}
}

// TestRedisZSetQueue_Close_NoBackgroundGoroutines proves the design claim
// that no background goroutine (dispatcher, auto-expiry) is spawned anywhere
// in the ZSET implementation, unlike the old dispatcher-based RedisQueue.
func TestRedisZSetQueue_Close_NoBackgroundGoroutines(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	// miniredis.RunT(t) would defer its own shutdown via t.Cleanup, which
	// only runs after this function's own defers -- too late for the
	// goleak check below. Manage the server lifecycle explicitly instead so
	// its accept-loop goroutine is provably gone before VerifyNone runs.
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("start miniredis: %v", err)
	}
	defer mr.Close()

	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	q := NewRedisZSetQueue(rdb, 10, 5, 5*time.Second, 5*time.Second)

	token, err := q.Enqueue(context.Background(), "user-goleak")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := q.WaitTurn(context.Background(), token); err != nil {
		t.Fatalf("waitturn: %v", err)
	}
	q.Leave(token)
	q.Close()
}

// TestRedisZSetQueue_Enqueue_FailsWhenRedisDown verifies Enqueue returns a
// wrapped (non-sentinel) error immediately when Redis is unavailable.
func TestRedisZSetQueue_Enqueue_FailsWhenRedisDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisZSetQueue(rdb, 10, 5, 5*time.Second, 5*time.Second)
	defer func() {
		mr.SetError("")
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

// TestRedisZSetQueue_WaitTurn_TimesOutWhenRedisDown verifies that when Redis
// is down, WaitTurn returns ErrQueueTimeout once the caller's context
// deadline fires (not a raw Redis/context error). Unlike the old dispatcher
// design, no "blocker" setup is needed here: there is no dispatcher to
// occupy, admission is attempted directly by the polling loop itself.
func TestRedisZSetQueue_WaitTurn_TimesOutWhenRedisDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisZSetQueue(rdb, 10, 5, 10*time.Second, 10*time.Second)
	defer func() {
		mr.SetError("")
		q.Close()
		rdb.Close()
	}()

	ctx := context.Background()
	token, err := q.Enqueue(ctx, "victim-timeout")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	mr.SetError("ERR connection refused")

	shortCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()

	err = q.WaitTurn(shortCtx, token)
	if !errors.Is(err, appErr.ErrQueueTimeout) {
		t.Fatalf("expected ErrQueueTimeout, got %v", err)
	}
}

// TestRedisZSetQueue_WaitTurnRecoversAfterRedisOutage verifies that WaitTurn's
// polling loop automatically resumes admitting once a transient Redis outage
// ends, without requiring a restart (renamed from the old
// "DispatcherRecoversAfterRedisOutage": there is no dispatcher in this design).
func TestRedisZSetQueue_WaitTurnRecoversAfterRedisOutage(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := NewRedisZSetQueue(rdb, 10, 5, 10*time.Second, 10*time.Second)
	defer func() {
		mr.SetError("")
		q.Close()
		rdb.Close()
	}()

	ctx := context.Background()
	token, err := q.Enqueue(ctx, "victim-recover")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	mr.SetError("ERR connection refused")

	victimDone := make(chan error, 1)
	go func() { victimDone <- q.WaitTurn(ctx, token) }()

	select {
	case err := <-victimDone:
		t.Fatalf("victim should still be blocked (Redis down), but got: %v", err)
	case <-time.After(200 * time.Millisecond):
		// expected
	}

	mr.SetError("")

	select {
	case err := <-victimDone:
		if err != nil {
			t.Fatalf("expected nil after Redis recovery, got %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("victim WaitTurn did not unblock after Redis recovery")
	}
	q.Leave(token)
}

// TestRedisZSetQueue_Dedup_ReleasedAfterLeave verifies the dedup slot is freed
// after Leave, allowing the same user to re-enqueue.
func TestRedisZSetQueue_Dedup_ReleasedAfterLeave(t *testing.T) {
	q, cleanup := newTestZSetQueue(t, 10, 5, 5*time.Second, 5*time.Second)
	defer cleanup()

	ctx := context.Background()

	token, err := q.Enqueue(ctx, "user-1")
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}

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

	_, err = q.Enqueue(ctx, "user-1")
	if err != nil {
		t.Fatalf("re-enqueue after Leave: %v", err)
	}
}
