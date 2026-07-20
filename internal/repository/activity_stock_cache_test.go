package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"ticket-system/internal/cache"
	"ticket-system/internal/repository"
)

// TestActivityRepo_ReadThroughCache verifies that when an ActivityRepo is given
// a stock cache, GetActivity serves tier+stock from Redis: a value read once is
// still served (stale) after the DB changes underneath, until the TTL lapses —
// then it reloads the fresh row. A cache-less repo always sees the fresh value.
func TestActivityRepo_ReadThroughCache(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	// Seed with a cache-less repo so setup writes don't populate the cache.
	plain := repository.NewActivityRepo(testDB, nil)
	created, err := plain.CreateActivity(ctx, "Concert", nil, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}
	activityID := created.ID
	tierID := created.Tiers[0].ID

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	const ttl = 30 * time.Second
	cached := repository.NewActivityRepo(testDB, cache.NewStockCache(rdb, ttl))

	// First read populates the cache; available = 100.
	got, err := cached.GetActivity(ctx, activityID)
	if err != nil {
		t.Fatalf("GetActivity (warm): %v", err)
	}
	if got.AvailableTickets != 100 {
		t.Fatalf("available = %d, want 100", got.AvailableTickets)
	}

	// Sell 30 directly in the DB (simulating a confirmed purchase).
	if _, err := testDB.ExecContext(ctx,
		`UPDATE ticket_stock SET confirmed_quantity = confirmed_quantity + 30
		 WHERE activity_id = $1 AND tier_id = $2`, activityID, tierID); err != nil {
		t.Fatalf("mutate stock: %v", err)
	}

	// Within TTL the cached repo still serves the stale value.
	stale, err := cached.GetActivity(ctx, activityID)
	if err != nil {
		t.Fatalf("GetActivity (hit): %v", err)
	}
	if stale.AvailableTickets != 100 {
		t.Fatalf("cached available = %d, want stale 100", stale.AvailableTickets)
	}

	// A cache-less repo sees the truth immediately.
	fresh, err := plain.GetActivity(ctx, activityID)
	if err != nil {
		t.Fatalf("GetActivity (plain): %v", err)
	}
	if fresh.AvailableTickets != 70 {
		t.Fatalf("plain available = %d, want 70", fresh.AvailableTickets)
	}

	// After the TTL lapses the cached repo reloads the fresh row.
	mr.FastForward(ttl + time.Second)
	reloaded, err := cached.GetActivity(ctx, activityID)
	if err != nil {
		t.Fatalf("GetActivity (post-expiry): %v", err)
	}
	if reloaded.AvailableTickets != 70 {
		t.Fatalf("reloaded available = %d, want 70", reloaded.AvailableTickets)
	}
}
