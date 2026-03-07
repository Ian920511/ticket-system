package retry_test

import (
	"context"
	"errors"
	"testing"
	"time"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/retry"
)

var errTransient = errors.New("transient error")
var errPermanent = errors.New("permanent error")

func fastPolicy(attempts int) retry.Policy {
	return retry.Policy{MaxAttempts: attempts, Delay: time.Millisecond}
}

func TestDo_SuccessOnFirstAttempt(t *testing.T) {
	calls := 0
	err := retry.Do(context.Background(), fastPolicy(5), func(e error) bool { return true }, func() error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call, got %d", calls)
	}
}

func TestDo_RetryableErrorEventuallySucceeds(t *testing.T) {
	calls := 0
	err := retry.Do(context.Background(), fastPolicy(5), func(e error) bool {
		return errors.Is(e, errTransient)
	}, func() error {
		calls++
		if calls < 3 {
			return errTransient
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls, got %d", calls)
	}
}

func TestDo_NonRetryableErrorStopsImmediately(t *testing.T) {
	calls := 0
	err := retry.Do(context.Background(), fastPolicy(5), func(e error) bool {
		return errors.Is(e, errTransient)
	}, func() error {
		calls++
		return errPermanent
	})
	if !errors.Is(err, errPermanent) {
		t.Fatalf("expected errPermanent, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call (no retry), got %d", calls)
	}
}

func TestDo_ExceedsMaxAttempts(t *testing.T) {
	calls := 0
	err := retry.Do(context.Background(), fastPolicy(3), func(e error) bool { return true }, func() error {
		calls++
		return errTransient
	})
	if !errors.Is(err, appErr.ErrRetryExceed) {
		t.Fatalf("expected ErrRetryExceed, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls, got %d", calls)
	}
}

func TestDo_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	calls := 0
	err := retry.Do(ctx, retry.Policy{MaxAttempts: 10, Delay: 100 * time.Millisecond}, func(e error) bool { return true }, func() error {
		calls++
		if calls == 2 {
			cancel()
		}
		return errTransient
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if calls > 3 {
		t.Fatalf("expected at most 3 calls before cancel takes effect, got %d", calls)
	}
}

func TestDefault(t *testing.T) {
	p := retry.Default()
	if p.MaxAttempts != 5 {
		t.Fatalf("expected MaxAttempts=5, got %d", p.MaxAttempts)
	}
	if p.Delay != 5*time.Second {
		t.Fatalf("expected Delay=5s, got %v", p.Delay)
	}
}

func TestDo_ContextPreCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	calls := 0
	err := retry.Do(ctx, fastPolicy(5), func(e error) bool { return true }, func() error {
		calls++
		return errTransient
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("expected fn never called, got %d calls", calls)
	}
}

func TestDo_MaxAttemptsOne(t *testing.T) {
	calls := 0
	err := retry.Do(context.Background(), fastPolicy(1), func(e error) bool { return true }, func() error {
		calls++
		return errTransient
	})

	if !errors.Is(err, appErr.ErrRetryExceed) {
		t.Fatalf("expected ErrRetryExceed, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call, got %d", calls)
	}
}

func TestDo_ContextDeadlineExceeded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	err := retry.Do(ctx, retry.Policy{MaxAttempts: 10, Delay: 100 * time.Millisecond}, func(e error) bool { return true }, func() error {
		return errTransient
	})

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestDo_IsRetryableReceivesCorrectError(t *testing.T) {
	var seen []error
	err := retry.Do(context.Background(), fastPolicy(3), func(e error) bool {
		seen = append(seen, e)
		return true
	}, func() error {
		return errTransient
	})

	if !errors.Is(err, appErr.ErrRetryExceed) {
		t.Fatalf("expected ErrRetryExceed, got %v", err)
	}
	for i, e := range seen {
		if !errors.Is(e, errTransient) {
			t.Fatalf("seen[%d]: expected errTransient, got %v", i, e)
		}
	}
}
