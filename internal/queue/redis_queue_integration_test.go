package queue

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/goleak"
)

// realRDB holds a connection to the real Redis instance (DB 1) used by integration
// tests. It is nil when TEST_REDIS_URL is not set, causing all tests here to skip.
var realRDB *redis.Client

// TestMain initialises a real Redis connection when TEST_REDIS_URL is provided.
// Uses DB 1 so integration tests are fully isolated from production data (DB 0).
func TestMain(m *testing.M) {
	if url := os.Getenv("TEST_REDIS_URL"); url != "" {
		rdb := redis.NewClient(&redis.Options{Addr: url, DB: 1})
		if err := rdb.Ping(context.Background()).Err(); err != nil {
			fmt.Fprintf(os.Stderr, "real redis ping failed: %v\n", err)
			os.Exit(1)
		}
		realRDB = rdb
	}
	code := m.Run()
	if realRDB != nil {
		realRDB.Close()
	}
	// Check for goroutine leaks after all cleanup is done. go-redis/v9's
	// maintnotifications circuit breaker manager spawns a per-client cleanup
	// goroutine that does not always exit synchronously on Close() -- a
	// library-internal detail unrelated to either queue implementation's own
	// goroutine footprint, so it is excluded here rather than papered over
	// with a delay.
	if err := goleak.Find(goleak.IgnoreTopFunction("github.com/redis/go-redis/v9/maintnotifications.(*CircuitBreakerManager).cleanupLoop")); err != nil {
		fmt.Fprintf(os.Stderr, "goroutine leak detected: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// skipIfNoRedis skips the test when TEST_REDIS_URL is not configured.
func skipIfNoRedis(t *testing.T) {
	t.Helper()
	if realRDB == nil {
		t.Skip("TEST_REDIS_URL not set — skipping real-Redis integration test")
	}
}

// flushTestDB wipes all keys in the test database (DB 1) to guarantee a clean slate.
func flushTestDB(t *testing.T) {
	t.Helper()
	if err := realRDB.FlushDB(context.Background()).Err(); err != nil {
		t.Fatalf("flushdb: %v", err)
	}
}

// TestRedisQueueReal_CrashRecovery verifies that a single orphaned token left in
// the processing list by a prior crash is cleaned up when a new RedisQueue starts.
func TestRedisQueueReal_CrashRecovery(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()

	orphanToken := "orphaned-token-real"
	orphanUserID := "user-crashed-real"
	realRDB.LPush(ctx, "ticket:queue:processing", orphanToken)
	realRDB.Set(ctx, fmt.Sprintf("ticket:queue:token:%s", orphanToken), orphanUserID, 5*time.Minute)
	realRDB.Set(ctx, fmt.Sprintf("ticket:queue:user:%s", orphanUserID), orphanToken, 5*time.Minute)

	q := NewRedisQueue(realRDB, 10, 5*time.Second)
	defer q.Close()

	if n, _ := realRDB.LLen(ctx, "ticket:queue:processing").Result(); n != 0 {
		t.Fatalf("expected processing list empty after recovery, got %d entries", n)
	}
	if _, err := realRDB.Get(ctx, fmt.Sprintf("ticket:queue:token:%s", orphanToken)).Result(); err != redis.Nil {
		t.Fatal("expected orphaned token key to be deleted")
	}
	if _, err := realRDB.Get(ctx, fmt.Sprintf("ticket:queue:user:%s", orphanUserID)).Result(); err != redis.Nil {
		t.Fatal("expected orphaned user key to be deleted")
	}
}

// TestRedisQueueReal_CrashRecovery_MultipleOrphans verifies that all orphaned tokens
// are cleaned up when multiple tokens are left in the processing list.
func TestRedisQueueReal_CrashRecovery_MultipleOrphans(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()

	type orphan struct {
		token  string
		userID string
	}
	orphans := []orphan{
		{"orphan-real-1", "user-real-crash-1"},
		{"orphan-real-2", "user-real-crash-2"},
		{"orphan-real-3", "user-real-crash-3"},
	}
	for _, o := range orphans {
		realRDB.LPush(ctx, "ticket:queue:processing", o.token)
		realRDB.Set(ctx, fmt.Sprintf("ticket:queue:token:%s", o.token), o.userID, 5*time.Minute)
		realRDB.Set(ctx, fmt.Sprintf("ticket:queue:user:%s", o.userID), o.token, 5*time.Minute)
	}

	q := NewRedisQueue(realRDB, 10, 5*time.Second)
	defer q.Close()

	if n, _ := realRDB.LLen(ctx, "ticket:queue:processing").Result(); n != 0 {
		t.Fatalf("expected processing list empty after recovery, got %d", n)
	}
	for _, o := range orphans {
		if _, err := realRDB.Get(ctx, fmt.Sprintf("ticket:queue:token:%s", o.token)).Result(); err != redis.Nil {
			t.Errorf("expected token key %s deleted", o.token)
		}
		if _, err := realRDB.Get(ctx, fmt.Sprintf("ticket:queue:user:%s", o.userID)).Result(); err != redis.Nil {
			t.Errorf("expected user key %s deleted", o.userID)
		}
	}
}

// TestRedisQueueReal_CrashRecovery_UserCanReenqueue verifies that after recovery
// frees the dedup slot, the previously-crashed user can enqueue and reach their turn.
func TestRedisQueueReal_CrashRecovery_UserCanReenqueue(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()

	orphanToken := "orphan-real-requeue"
	orphanUserID := "user-real-requeue"
	realRDB.LPush(ctx, "ticket:queue:processing", orphanToken)
	realRDB.Set(ctx, fmt.Sprintf("ticket:queue:token:%s", orphanToken), orphanUserID, 5*time.Minute)
	realRDB.Set(ctx, fmt.Sprintf("ticket:queue:user:%s", orphanUserID), orphanToken, 5*time.Minute)

	q := NewRedisQueue(realRDB, 10, 5*time.Second)
	defer q.Close()

	// Dedup slot must be freed: same user can enqueue again.
	token, err := q.Enqueue(ctx, orphanUserID)
	if err != nil {
		t.Fatalf("expected re-enqueue to succeed after recovery, got %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- q.WaitTurn(ctx, token) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WaitTurn after recovery: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WaitTurn did not return within timeout")
	}
	q.Leave(token)
}

// TestRedisQueueReal_CrashRecovery_PartialState verifies that recovery handles the
// edge case where the token→userID reverse-lookup key is missing (crash mid-write).
func TestRedisQueueReal_CrashRecovery_PartialState(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()

	// Only the processing list entry — no reverse-lookup key.
	realRDB.LPush(ctx, "ticket:queue:processing", "orphan-real-partial")

	// Must not panic; processing list must still be cleared.
	q := NewRedisQueue(realRDB, 10, 5*time.Second)
	defer q.Close()

	if n, _ := realRDB.LLen(ctx, "ticket:queue:processing").Result(); n != 0 {
		t.Fatalf("expected processing list empty after partial-state recovery, got %d", n)
	}
}

// TestRedisQueueReal_CrashRecovery_CapacityRestored verifies that orphaned tokens in
// the processing list do not permanently consume capacity after recovery.
func TestRedisQueueReal_CrashRecovery_CapacityRestored(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	ctx := context.Background()
	const maxSize = 2

	// Fill processing list with orphans equal to maxSize.
	for i := 0; i < maxSize; i++ {
		realRDB.LPush(ctx, "ticket:queue:processing", fmt.Sprintf("orphan-real-cap-%d", i))
	}

	q := NewRedisQueue(realRDB, maxSize, 5*time.Second)
	defer q.Close()

	// After recovery all slots must be available.
	for i := 0; i < maxSize; i++ {
		if _, err := q.Enqueue(ctx, fmt.Sprintf("user-real-cap-%d", i)); err != nil {
			t.Fatalf("enqueue[%d] blocked after capacity recovery: %v", i, err)
		}
	}
}
