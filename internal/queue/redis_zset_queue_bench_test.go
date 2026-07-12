package queue

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// BenchmarkRedisZSetQueue_Enqueue measures the cost of a single Enqueue call
// (SETNX dedup + SET liveness key + the zsetEnqueueScript Lua round trip).
// maxSize=0 (unlimited) guarantees ErrQueueFull is never hit regardless of
// how large b.N grows across calibration runs.
func BenchmarkRedisZSetQueue_Enqueue(b *testing.B) {
	q, cleanup := newTestZSetQueue(b, 0, 8, time.Minute, time.Minute)
	defer cleanup()

	userIDs := make([]string, b.N)
	for i := range userIDs {
		userIDs[i] = fmt.Sprintf("bench-user-%d", i)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := q.Enqueue(context.Background(), userIDs[i]); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRedisZSetQueue_WaitTurn measures the cost of a single admitted
// WaitTurn call on its very first poll (the zero-sleep fast path). Tokens are
// pre-enqueued before ResetTimer so the timed loop only pays for admission.
// admissionWindow is sized to b.N+1: admission requires both rank < W and
// ZCARD(processing) < W, and since these calls never Leave, the processing
// count grows by one per call -- W must stay above the running count for
// every one of the b.N calls to hit the fast path.
func BenchmarkRedisZSetQueue_WaitTurn(b *testing.B) {
	q, cleanup := newTestZSetQueue(b, 0, b.N+1, time.Minute, time.Minute)
	defer cleanup()

	tokens := make([]Token, b.N)
	for i := 0; i < b.N; i++ {
		tok, err := q.Enqueue(context.Background(), "")
		if err != nil {
			b.Fatal(err)
		}
		tokens[i] = tok
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := q.WaitTurn(context.Background(), tokens[i]); err != nil {
			b.Fatal(err)
		}
	}
}
