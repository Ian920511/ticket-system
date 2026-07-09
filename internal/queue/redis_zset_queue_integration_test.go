package queue

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// Real-Redis mirrors of the miniredis self-healing tests in
// redis_zset_queue_test.go. Reuses the package-level realRDB, skipIfNoRedis,
// and flushTestDB defined in redis_queue_integration_test.go's TestMain.

// TestRedisZSetQueueReal_StaleProcessingEntry_SelfExpires verifies a single
// processing entry left behind by a prior crash is lazily evicted by score
// against real Redis, with no synchronous recovery routine at startup.
func TestRedisZSetQueueReal_StaleProcessingEntry_SelfExpires(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()
	const processingSlotTTL = 5 * time.Second

	staleScore := float64(time.Now().Add(-processingSlotTTL - time.Second).UnixMilli())
	if err := realRDB.ZAdd(ctx, "ticket:queue:v2:processing", redis.Z{Score: staleScore, Member: "stale-token-real"}).Err(); err != nil {
		t.Fatalf("seed stale processing entry: %v", err)
	}

	q := NewRedisZSetQueue(realRDB, 10, 5, 5*time.Second, processingSlotTTL)
	defer q.Close()

	token, err := q.Enqueue(ctx, "user-after-crash-real")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if n, _ := realRDB.ZCard(ctx, "ticket:queue:v2:processing").Result(); n != 0 {
		t.Fatalf("expected stale processing entry to be expired, got %d remaining", n)
	}

	if err := q.WaitTurn(ctx, token); err != nil {
		t.Fatalf("expected admission to succeed, got %v", err)
	}
	q.Leave(token)
}

// TestRedisZSetQueueReal_StaleProcessingEntries_MultipleSelfExpire verifies
// all stale processing entries (not just the first) are lazily evicted.
func TestRedisZSetQueueReal_StaleProcessingEntries_MultipleSelfExpire(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()
	const processingSlotTTL = 5 * time.Second

	staleScore := float64(time.Now().Add(-processingSlotTTL - time.Second).UnixMilli())
	for i := 0; i < 3; i++ {
		member := fmt.Sprintf("stale-token-real-%d", i)
		if err := realRDB.ZAdd(ctx, "ticket:queue:v2:processing", redis.Z{Score: staleScore, Member: member}).Err(); err != nil {
			t.Fatalf("seed stale processing entry %d: %v", i, err)
		}
	}

	q := NewRedisZSetQueue(realRDB, 10, 5, 5*time.Second, processingSlotTTL)
	defer q.Close()

	if _, err := q.Enqueue(ctx, "user-after-crash-real"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	if n, _ := realRDB.ZCard(ctx, "ticket:queue:v2:processing").Result(); n != 0 {
		t.Fatalf("expected all stale processing entries expired, got %d remaining", n)
	}
}

// TestRedisZSetQueueReal_StaleProcessingEntries_DoNotBlockCapacity verifies
// that stale processing entries filling maxSize do not permanently consume
// capacity (mirrors the old CrashRecovery_CapacityRestored case).
func TestRedisZSetQueueReal_StaleProcessingEntries_DoNotBlockCapacity(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()
	const maxSize = 2
	const processingSlotTTL = 5 * time.Second

	staleScore := float64(time.Now().Add(-processingSlotTTL - time.Second).UnixMilli())
	for i := 0; i < maxSize; i++ {
		member := fmt.Sprintf("stale-cap-real-%d", i)
		if err := realRDB.ZAdd(ctx, "ticket:queue:v2:processing", redis.Z{Score: staleScore, Member: member}).Err(); err != nil {
			t.Fatalf("seed stale entry %d: %v", i, err)
		}
	}

	q := NewRedisZSetQueue(realRDB, maxSize, 5, 5*time.Second, processingSlotTTL)
	defer q.Close()

	for i := 0; i < maxSize; i++ {
		_, err := q.Enqueue(ctx, fmt.Sprintf("user-cap-real-%d", i))
		if err != nil {
			t.Fatalf("enqueue[%d] after stale entries should have expired: %v (capacity blocked?)", i, err)
		}
	}
}

// TestRedisZSetQueueReal_DeadWaitingEntry_UserCanReenqueueAfterLeaseExpiry
// mirrors the old CrashRecovery_UserCanReenqueue case: a caller that
// enqueued and crashed before ever calling WaitTurn leaves a waiting entry
// with no live lease. Once the lease genuinely expires (real TTL, not
// simulated), a different live caller's admission attempt GCs it, and the
// crashed caller's own userID becomes free to re-enqueue.
func TestRedisZSetQueueReal_DeadWaitingEntry_UserCanReenqueueAfterLeaseExpiry(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	const waitLeaseTTL = 1 * time.Second
	q := NewRedisZSetQueue(realRDB, 10, 5, waitLeaseTTL, 5*time.Second)
	defer q.Close()

	ctx := context.Background()

	if _, err := q.Enqueue(ctx, "user-abandoned-real"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// WaitTurn is deliberately never called for this token.

	time.Sleep(waitLeaseTTL + 500*time.Millisecond)

	token, err := q.Enqueue(ctx, "user-live-real")
	if err != nil {
		t.Fatalf("live enqueue: %v", err)
	}
	if err := q.WaitTurn(ctx, token); err != nil {
		t.Fatalf("expected live user to be admitted, got %v", err)
	}
	q.Leave(token)

	if n, _ := realRDB.ZCard(ctx, "ticket:queue:v2:z").Result(); n != 0 {
		t.Fatalf("expected abandoned entry to be GC'd, got %d remaining in waiting set", n)
	}

	if _, err := q.Enqueue(ctx, "user-abandoned-real"); err != nil {
		t.Fatalf("expected re-enqueue to succeed after lease expiry, got %v", err)
	}
}
