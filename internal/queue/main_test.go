package queue

import (
	"context"
	"fmt"
	"os"
	"testing"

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
	// library-internal detail unrelated to the queue implementation's own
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
