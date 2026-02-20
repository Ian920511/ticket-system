package retry

import (
	"context"
	"time"

	appErr "ticket-system/internal/errors"
)

type Policy struct {
	MaxAttempts int
	Delay       time.Duration
}

func Default() Policy {
	return Policy{
		MaxAttempts: 5,
		Delay:       5 * time.Second,
	}
}

// Do executes fn up to p.MaxAttempts times. Between attempts it waits p.Delay.
// It stops early if fn succeeds, isRetryable returns false, or ctx is cancelled.
// Returns ErrRetryExceed if all attempts are exhausted.
func Do(ctx context.Context, p Policy, isRetryable func(error) bool, fn func() error) error {
	var last error
	for i := 0; i < p.MaxAttempts; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		last = fn()
		if last == nil {
			return nil
		}
		if !isRetryable(last) {
			return last
		}
		if i < p.MaxAttempts-1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(p.Delay):
			}
		}
	}
	return appErr.ErrRetryExceed
}
