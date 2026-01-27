package queue

import "sync"

type Limiter struct {
	capacity int
	current  int
	mutex    sync.Mutex
}

func NewLimiter(capacity int) *Limiter {
	return &Limiter{
		capacity: capacity,
	}
}

func (l *Limiter) TryEnter() bool {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	if l.current >= l.capacity {
		return false
	}

	l.current++
	return true
}

func (l *Limiter) Leave() {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	if l.current > 0 {
		l.current--
	}
}
