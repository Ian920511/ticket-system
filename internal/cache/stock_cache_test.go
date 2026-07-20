package cache_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"ticket-system/internal/cache"
	"ticket-system/internal/repository"
)

func newTestCache(t *testing.T, ttl time.Duration) (*cache.StockCache, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return cache.NewStockCache(rdb, ttl), mr, rdb
}

func tier(id, activityID int64, total, confirmed, active int) *repository.Tier {
	return &repository.Tier{
		ID:                 id,
		ActivityID:         activityID,
		Name:               "GA",
		PriceCents:         100,
		Currency:           "TWD",
		TotalTickets:       total,
		ConfirmedTickets:   confirmed,
		ActiveReservations: active,
		AvailableTickets:   total - confirmed - active,
	}
}

// fakeLoader stands in for the Postgres tier+stock query.
type fakeLoader struct {
	source   map[int64][]*repository.Tier
	err      error
	calls    int
	lastMiss []int64
}

func (f *fakeLoader) load(missIDs []int64) (map[int64][]*repository.Tier, error) {
	f.calls++
	f.lastMiss = append([]int64(nil), missIDs...)
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[int64][]*repository.Tier, len(missIDs))
	for _, id := range missIDs {
		out[id] = f.source[id]
	}
	return out, nil
}

func assertTiersEqual(t *testing.T, got, want []*repository.Tier) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("tier count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if *got[i] != *want[i] {
			t.Fatalf("tier[%d] = %+v, want %+v", i, *got[i], *want[i])
		}
	}
}

func TestLoad_AllMiss_PopulatesThenServesFromCache(t *testing.T) {
	sc, _, _ := newTestCache(t, 10*time.Second)
	loader := &fakeLoader{source: map[int64][]*repository.Tier{
		1: {tier(10, 1, 100, 10, 5)},
		2: {tier(20, 2, 50, 0, 0), tier(21, 2, 30, 1, 2)},
	}}

	// First call: everything misses, loader fills all ids and writes back.
	got, err := sc.Load(context.Background(), []int64{1, 2}, loader.load)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loader.calls != 1 {
		t.Fatalf("loader calls = %d, want 1", loader.calls)
	}
	assertTiersEqual(t, got[1], loader.source[1])
	assertTiersEqual(t, got[2], loader.source[2])

	// Second call: both hit; loader must not run again.
	got2, err := sc.Load(context.Background(), []int64{1, 2}, loader.load)
	if err != nil {
		t.Fatalf("Load(2): %v", err)
	}
	if loader.calls != 1 {
		t.Fatalf("loader calls after cache hit = %d, want 1", loader.calls)
	}
	assertTiersEqual(t, got2[1], loader.source[1])
	assertTiersEqual(t, got2[2], loader.source[2])
}

func TestLoad_PartialHit_LoadsOnlyMisses(t *testing.T) {
	sc, _, _ := newTestCache(t, 10*time.Second)
	loader := &fakeLoader{source: map[int64][]*repository.Tier{
		1: {tier(10, 1, 100, 10, 5)},
		2: {tier(20, 2, 50, 0, 0)},
	}}

	// Warm id=1 only.
	if _, err := sc.Load(context.Background(), []int64{1}, loader.load); err != nil {
		t.Fatalf("warm Load: %v", err)
	}
	loader.calls = 0
	loader.lastMiss = nil

	got, err := sc.Load(context.Background(), []int64{1, 2}, loader.load)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loader.calls != 1 {
		t.Fatalf("loader calls = %d, want 1", loader.calls)
	}
	if len(loader.lastMiss) != 1 || loader.lastMiss[0] != 2 {
		t.Fatalf("loader miss ids = %v, want [2]", loader.lastMiss)
	}
	assertTiersEqual(t, got[1], loader.source[1])
	assertTiersEqual(t, got[2], loader.source[2])
}

func TestLoad_RedisDown_DegradesToLoader(t *testing.T) {
	sc, mr, _ := newTestCache(t, 10*time.Second)
	loader := &fakeLoader{source: map[int64][]*repository.Tier{
		1: {tier(10, 1, 100, 10, 5)},
		2: {tier(20, 2, 50, 0, 0)},
	}}

	mr.Close() // Redis unavailable.

	got, err := sc.Load(context.Background(), []int64{1, 2}, loader.load)
	if err != nil {
		t.Fatalf("Load should degrade, not fail: %v", err)
	}
	if loader.calls != 1 {
		t.Fatalf("loader calls = %d, want 1", loader.calls)
	}
	// Whole set goes to the loader when Redis is down.
	if len(loader.lastMiss) != 2 {
		t.Fatalf("loader ids = %v, want both", loader.lastMiss)
	}
	assertTiersEqual(t, got[1], loader.source[1])
	assertTiersEqual(t, got[2], loader.source[2])
}

func TestLoad_TTLExpiry_ReloadsFromLoader(t *testing.T) {
	sc, mr, _ := newTestCache(t, 10*time.Second)
	loader := &fakeLoader{source: map[int64][]*repository.Tier{
		1: {tier(10, 1, 100, 10, 5)},
	}}

	if _, err := sc.Load(context.Background(), []int64{1}, loader.load); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	mr.FastForward(11 * time.Second) // past TTL

	if _, err := sc.Load(context.Background(), []int64{1}, loader.load); err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if loader.calls != 2 {
		t.Fatalf("loader calls = %d, want 2 (reload after expiry)", loader.calls)
	}
}

func TestLoad_LoaderError_Propagates(t *testing.T) {
	sc, _, _ := newTestCache(t, 10*time.Second)
	wantErr := errors.New("db down")
	loader := &fakeLoader{err: wantErr}

	_, err := sc.Load(context.Background(), []int64{1}, loader.load)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

// The cached value must round-trip the availability numbers verbatim so a hit
// shows exactly what the DB loader computed.
func TestLoad_PreservesAvailabilityAcrossCache(t *testing.T) {
	sc, _, _ := newTestCache(t, 10*time.Second)
	loader := &fakeLoader{source: map[int64][]*repository.Tier{
		1: {tier(100, 1, 100, 30, 20)}, // available = 50
	}}

	if _, err := sc.Load(context.Background(), []int64{1}, loader.load); err != nil {
		t.Fatalf("warm Load: %v", err)
	}
	got, err := sc.Load(context.Background(), []int64{1}, loader.load)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got[1][0].AvailableTickets != 50 {
		t.Fatalf("cached available = %d, want 50", got[1][0].AvailableTickets)
	}
	assertTiersEqual(t, got[1], loader.source[1])
}
