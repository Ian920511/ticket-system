package retry

import "time"

type Policy struct {
	MaxAttempts int
	Delay       time.Duration
}

func Default() Policy {
	return Policy{
		MaxAttempts: 5,
		Delay:       100 * time.Millisecond,
	}
}
