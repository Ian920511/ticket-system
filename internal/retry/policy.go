package retry

import (
	"context"
	"math/rand/v2"
	"time"

	appErr "ticket-system/internal/errors"
)

// Policy defines exponential backoff with full jitter: the wait before the
// i-th retry is uniform in [0, min(MaxDelay, BaseDelay·2^i)). Full jitter
// de-synchronises rejected request bursts so they do not retry in lockstep
// (fixed intervals send the whole burst back at the same instant).
type Policy struct {
	MaxAttempts int
	BaseDelay   time.Duration // backoff window for the first retry
	MaxDelay    time.Duration // upper cap on the backoff window
}

// Default keeps the total retry budget in single-digit seconds: worst case
// ~1.4s of backoff across 4 attempts (windows 200ms/400ms/800ms).
func Default() Policy {
	return Policy{
		MaxAttempts: 4,
		BaseDelay:   200 * time.Millisecond,
		MaxDelay:    3 * time.Second,
	}
}

// backoff returns the jittered wait after the attempt-th failure (0-based).
func (p Policy) backoff(attempt int) time.Duration {
	window := p.BaseDelay
	for i := 0; i < attempt && window < p.MaxDelay; i++ {
		window *= 2
	}
	if p.MaxDelay > 0 && window > p.MaxDelay {
		window = p.MaxDelay
	}
	if window <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(window)))
}

// Do executes fn up to p.MaxAttempts times. Between attempts it waits for a
// jittered exponential backoff (see Policy). It stops early if fn succeeds,
// isRetryable returns false, or ctx is cancelled.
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
			case <-time.After(p.backoff(i)):
			}
		}
	}
	return appErr.ErrRetryExceed
}
