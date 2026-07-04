package retry

import (
	"testing"
	"time"
)

// TestBackoff_WindowBounds verifies full jitter stays within
// [0, min(MaxDelay, BaseDelay·2^attempt)) for growing attempts.
func TestBackoff_WindowBounds(t *testing.T) {
	p := Policy{MaxAttempts: 10, BaseDelay: 100 * time.Millisecond, MaxDelay: 3 * time.Second}

	expectedWindows := []time.Duration{
		100 * time.Millisecond, // attempt 0
		200 * time.Millisecond, // attempt 1
		400 * time.Millisecond, // attempt 2
		800 * time.Millisecond, // attempt 3
	}
	for attempt, window := range expectedWindows {
		for i := 0; i < 50; i++ {
			d := p.backoff(attempt)
			if d < 0 || d >= window {
				t.Fatalf("attempt %d: backoff %v outside [0, %v)", attempt, d, window)
			}
		}
	}
}

// TestBackoff_CapApplied verifies the window never exceeds MaxDelay no matter
// how many attempts have failed.
func TestBackoff_CapApplied(t *testing.T) {
	p := Policy{MaxAttempts: 100, BaseDelay: 200 * time.Millisecond, MaxDelay: 3 * time.Second}

	for i := 0; i < 200; i++ {
		if d := p.backoff(60); d >= p.MaxDelay {
			t.Fatalf("backoff %v exceeded cap %v", d, p.MaxDelay)
		}
	}
}

// TestBackoff_ZeroBase verifies a zero/negative base yields no sleep instead
// of panicking in rand.Int64N.
func TestBackoff_ZeroBase(t *testing.T) {
	for _, base := range []time.Duration{0, -time.Second} {
		p := Policy{MaxAttempts: 3, BaseDelay: base, MaxDelay: time.Second}
		if d := p.backoff(0); d != 0 {
			t.Fatalf("base %v: expected 0 backoff, got %v", base, d)
		}
	}
}

// TestBackoff_JitterVaries verifies delays are actually randomised: with a
// 100ms window, 20 identical draws are practically impossible.
func TestBackoff_JitterVaries(t *testing.T) {
	p := Policy{MaxAttempts: 5, BaseDelay: 100 * time.Millisecond, MaxDelay: time.Second}

	first := p.backoff(0)
	for i := 0; i < 19; i++ {
		if p.backoff(0) != first {
			return
		}
	}
	t.Fatalf("20 consecutive backoff draws were all %v — jitter not applied", first)
}
