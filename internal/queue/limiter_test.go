package queue

import (
	"sync"
	"testing"
)

func TestInMemoryGate_TryEnter_UnderCapacity(t *testing.T) {
	g := NewInMemoryGate(3)
	if !g.TryEnter() {
		t.Fatal("expected TryEnter to return true when under capacity")
	}
	if !g.TryEnter() {
		t.Fatal("expected second TryEnter to return true")
	}
}

func TestInMemoryGate_TryEnter_AtCapacity(t *testing.T) {
	g := NewInMemoryGate(2)
	g.TryEnter()
	g.TryEnter()
	if g.TryEnter() {
		t.Fatal("expected TryEnter to return false when at capacity")
	}
}

func TestInMemoryGate_Leave_DecrementsCounter(t *testing.T) {
	g := NewInMemoryGate(1)
	if !g.TryEnter() {
		t.Fatal("expected first TryEnter to succeed")
	}
	if g.TryEnter() {
		t.Fatal("expected second TryEnter to fail at capacity")
	}
	g.Leave()
	if !g.TryEnter() {
		t.Fatal("expected TryEnter to succeed after Leave")
	}
}

func TestInMemoryGate_Leave_NoUnderflow(t *testing.T) {
	g := NewInMemoryGate(1)
	// Leave without ever entering — must not underflow
	g.Leave()
	g.Leave()
	if !g.TryEnter() {
		t.Fatal("expected TryEnter to succeed: current must not go below 0")
	}
}

func TestInMemoryGate_Concurrent(t *testing.T) {
	const goroutines = 50
	g := NewInMemoryGate(goroutines)

	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g.TryEnter()
			g.Leave()
		}()
	}
	wg.Wait()

	// After all goroutines finish, gate should be fully available again
	if !g.TryEnter() {
		t.Fatal("expected gate to be available after all goroutines completed")
	}
}
