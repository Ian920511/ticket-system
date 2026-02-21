package queue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	appErr "ticket-system/internal/errors"
)

// newTestQueue creates a queue with sensible defaults for testing.
func newTestQueue(maxSize int, timeout time.Duration) Queue {
	return NewFIFOQueue(maxSize, timeout)
}

// TestEnqueue_ReturnsToken verifies Enqueue returns a non-empty token.
func TestEnqueue_ReturnsToken(t *testing.T) {
	q := newTestQueue(10, time.Second)
	defer q.Close()

	token, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token")
	}
}

// TestEnqueue_QueueFull returns ErrQueueFull when capacity is reached.
func TestEnqueue_QueueFull(t *testing.T) {
	q := newTestQueue(1, 5*time.Second)
	defer q.Close()

	ctx := context.Background()
	_, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("first enqueue failed: %v", err)
	}

	_, err = q.Enqueue(ctx, "")
	if !errors.Is(err, appErr.ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull, got %v", err)
	}
}

// TestEnqueue_ClosedQueue returns ErrQueueClosed after Close().
func TestEnqueue_ClosedQueue(t *testing.T) {
	q := newTestQueue(10, time.Second)
	q.Close()

	_, err := q.Enqueue(context.Background(), "")
	if !errors.Is(err, appErr.ErrQueueClosed) {
		t.Fatalf("expected ErrQueueClosed, got %v", err)
	}
}

// TestWaitTurn_SingleEntry returns nil immediately when token is at front.
func TestWaitTurn_SingleEntry(t *testing.T) {
	q := newTestQueue(10, 5*time.Second)
	defer q.Close()

	token, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("enqueue failed: %v", err)
	}

	err = q.WaitTurn(context.Background(), token)
	if err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
}

// TestWaitTurn_TokenNotFound returns ErrQueueTimeout for unknown token.
func TestWaitTurn_TokenNotFound(t *testing.T) {
	q := newTestQueue(10, 5*time.Second)
	defer q.Close()

	err := q.WaitTurn(context.Background(), Token("does-not-exist"))
	if !errors.Is(err, appErr.ErrQueueTimeout) {
		t.Fatalf("expected ErrQueueTimeout, got %v", err)
	}
}

// TestWaitTurn_QueueClosed returns ErrQueueClosed when queue is closed while waiting.
func TestWaitTurn_QueueClosed(t *testing.T) {
	q := newTestQueue(10, 5*time.Second)

	// Enqueue a blocker at position 0.
	blocker, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("blocker enqueue failed: %v", err)
	}
	_ = blocker

	// Enqueue our token at position 1.
	token, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("second enqueue failed: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- q.WaitTurn(context.Background(), token)
	}()

	// Give WaitTurn time to block.
	time.Sleep(20 * time.Millisecond)
	q.Close()

	select {
	case err := <-done:
		if !errors.Is(err, appErr.ErrQueueClosed) {
			t.Fatalf("expected ErrQueueClosed, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("WaitTurn did not unblock after Close()")
	}
}

// TestWaitTurn_ContextCancelled unblocks WaitTurn when context is cancelled.
func TestWaitTurn_ContextCancelled(t *testing.T) {
	q := newTestQueue(10, 5*time.Second)
	defer q.Close()

	// Blocker at front.
	_, err := q.Enqueue(context.Background(), "")
	if err != nil {
		t.Fatalf("blocker enqueue: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	token, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("token enqueue: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- q.WaitTurn(ctx, token)
	}()

	time.Sleep(20 * time.Millisecond)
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

// TestLeave_UnblocksNextWaiter verifies the first waiter's Leave() lets the next one through.
func TestLeave_UnblocksNextWaiter(t *testing.T) {
	q := newTestQueue(10, 5*time.Second)
	defer q.Close()

	ctx := context.Background()

	first, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	second, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("second enqueue: %v", err)
	}

	// First must wait its own turn (already at front).
	if err := q.WaitTurn(ctx, first); err != nil {
		t.Fatalf("first WaitTurn: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- q.WaitTurn(ctx, second)
	}()

	// second is not at front yet.
	select {
	case <-done:
		t.Fatal("second should still be blocked")
	case <-time.After(20 * time.Millisecond):
		// expected: second is still waiting
	}

	// First leaves → second should become front.
	q.Leave(first)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second WaitTurn: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("second WaitTurn did not unblock after Leave()")
	}
}

// TestLeave_EmptyQueue does not panic when queue is empty.
func TestLeave_EmptyQueue(t *testing.T) {
	q := newTestQueue(10, time.Second)
	defer q.Close()

	// Should not panic.
	q.Leave(Token("ghost-token"))
}

// TestLeave_NonExistentToken is a no-op for unknown tokens.
func TestLeave_NonExistentToken(t *testing.T) {
	q := newTestQueue(10, 5*time.Second)
	defer q.Close()

	token, _ := q.Enqueue(context.Background(), "")

	// Remove an unrelated token – should not affect real token.
	q.Leave(Token("unknown"))

	if err := q.WaitTurn(context.Background(), token); err != nil {
		t.Fatalf("real token wait turn failed: %v", err)
	}
}

// TestTokenTimeout_AutoRemoved verifies token is removed from queue after timeout.
func TestTokenTimeout_AutoRemoved(t *testing.T) {
	timeout := 50 * time.Millisecond
	q := newTestQueue(10, timeout)
	defer q.Close()

	ctx := context.Background()

	// Enqueue a blocker first.
	_, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("blocker enqueue: %v", err)
	}

	// Enqueue our token at position 1 with short timeout.
	token, err := q.Enqueue(ctx, "")
	if err != nil {
		t.Fatalf("token enqueue: %v", err)
	}

	// Wait longer than timeout so the auto-remove goroutine fires.
	time.Sleep(timeout + 50*time.Millisecond)

	// WaitTurn should immediately return ErrQueueTimeout because token was removed.
	err = q.WaitTurn(ctx, token)
	if !errors.Is(err, appErr.ErrQueueTimeout) {
		t.Fatalf("expected ErrQueueTimeout after timeout, got %v", err)
	}
}

// TestFIFO_OrderingGuarantee verifies goroutines are served in enqueue order.
func TestFIFO_OrderingGuarantee(t *testing.T) {
	const n = 5
	q := newTestQueue(n+1, 10*time.Second)
	defer q.Close()

	ctx := context.Background()
	tokens := make([]Token, n)

	// Enqueue n tokens sequentially to guarantee order.
	for i := range tokens {
		tok, err := q.Enqueue(ctx, "")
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

	wg.Wait()

	// Verify FIFO order.
	for i, v := range order {
		if v != i {
			t.Fatalf("FIFO violated: got order %v, want 0,1,2,...", order)
		}
	}
}

// TestConcurrentEnqueue verifies concurrent enqueues stay within capacity (race detector).
func TestConcurrentEnqueue(t *testing.T) {
	const capacity = 50
	q := newTestQueue(capacity, 10*time.Second)
	defer q.Close()

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		success int
	)

	for i := 0; i < capacity*2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := q.Enqueue(context.Background(), "")
			if err == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}()
	}

	wg.Wait()

	if success > capacity {
		t.Fatalf("queue exceeded capacity: %d tokens enqueued into queue of size %d", success, capacity)
	}
}

// TestClose_BroadcastsToAllWaiters ensures Close() unblocks all waiting goroutines.
func TestClose_BroadcastsToAllWaiters(t *testing.T) {
	const n = 5
	q := newTestQueue(n+1, 10*time.Second)

	ctx := context.Background()
	tokens := make([]Token, n+1)

	for i := range tokens {
		tok, err := q.Enqueue(ctx, "")
		if err != nil {
			t.Fatalf("enqueue[%d]: %v", i, err)
		}
		tokens[i] = tok
	}

	// All tokens except the first are waiting behind the blocker.
	errs := make(chan error, n)
	for _, tok := range tokens[1:] {
		go func(t Token) {
			errs <- q.WaitTurn(ctx, t)
		}(tok)
	}

	time.Sleep(20 * time.Millisecond)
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
