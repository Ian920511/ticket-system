// Package cache holds Redis-backed read-through caches for hot read paths.
//
// The stock cache is a DISPLAY-only accelerator for the activity browse/detail
// endpoints. It never participates in the sell decision: reservation creation
// and all stock mutations stay in Postgres (the source of truth). A stale cache
// entry can at worst show a slightly optimistic "tickets left" number to a
// browsing user; the reservation UPDATE still rejects oversell atomically.
package cache

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"ticket-system/internal/metrics"
	"ticket-system/internal/repository"
)

// keyPrefix follows the project convention ticket:<domain>:<version>:<id>.
const keyPrefix = "ticket:stock:v1:activity:"

// StockCache is a read-through cache for per-activity tier+stock data, keyed by
// activity_id. Values are the exact []*repository.Tier the DB loader produces,
// serialized as JSON, with a short TTL so the displayed stock is never more than
// ttl out of date. On any Redis error it degrades to the DB loader — the request
// never fails because of the cache.
type StockCache struct {
	rdb *redis.Client
	ttl time.Duration
}

// NewStockCache constructs a StockCache backed by rdb with the given entry TTL.
func NewStockCache(rdb *redis.Client, ttl time.Duration) *StockCache {
	return &StockCache{rdb: rdb, ttl: ttl}
}

func cacheKey(activityID int64) string {
	return keyPrefix + strconv.FormatInt(activityID, 10)
}

// Load returns tier+stock data for activityIDs, serving hits from Redis and
// filling misses via loader (which must query only the ids it is given, as one
// batch). Freshly loaded entries are written back with the configured TTL.
//
// loader is the DB read path; it is the single place the availability formula
// lives, so cached values are stored verbatim and never recomputed here.
func (c *StockCache) Load(
	ctx context.Context,
	activityIDs []int64,
	loader func(missIDs []int64) (map[int64][]*repository.Tier, error),
) (map[int64][]*repository.Tier, error) {
	keys := make([]string, len(activityIDs))
	for i, id := range activityIDs {
		keys[i] = cacheKey(id)
	}

	vals, err := c.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		// Redis unavailable: fall back to loading everything from the DB.
		metrics.StockCacheTotal.WithLabelValues("error").Inc()
		return loader(activityIDs)
	}

	result := make(map[int64][]*repository.Tier, len(activityIDs))
	var miss []int64
	for i, v := range vals {
		s, ok := v.(string)
		if !ok {
			// Key absent (nil) -> miss.
			miss = append(miss, activityIDs[i])
			continue
		}
		var tiers []*repository.Tier
		if err := json.Unmarshal([]byte(s), &tiers); err != nil {
			// Corrupt entry: treat as a miss and let the loader overwrite it.
			miss = append(miss, activityIDs[i])
			continue
		}
		metrics.StockCacheTotal.WithLabelValues("hit").Inc()
		result[activityIDs[i]] = tiers
	}

	if len(miss) == 0 {
		return result, nil
	}

	loaded, err := loader(miss)
	if err != nil {
		return nil, err
	}

	pipe := c.rdb.Pipeline()
	for _, id := range miss {
		metrics.StockCacheTotal.WithLabelValues("miss").Inc()
		tiers := loaded[id]
		result[id] = tiers
		b, err := json.Marshal(tiers)
		if err != nil {
			continue
		}
		pipe.Set(ctx, cacheKey(id), b, c.ttl)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		// Write-back failed: result is already correct from the DB, so only
		// record the degradation and move on.
		metrics.StockCacheTotal.WithLabelValues("error").Inc()
	}

	return result, nil
}
