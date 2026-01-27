package queue

import "sync"

type InMemoryGate struct {
	capacity int
	current  int
	mutex    sync.Mutex
}

func NewInMemoryGate(capacity int) *InMemoryGate {
	return &InMemoryGate{
		capacity: capacity,
	}
}

func (g *InMemoryGate) TryEnter() bool {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	if g.current >= g.capacity {
		return false
	}

	g.current++
	return true
}

func (g *InMemoryGate) Leave() {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	if g.current > 0 {
		g.current--
	}
}
