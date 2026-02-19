package metrics

import (
	"context"
	"database/sql"
	"time"
)

// DBStatsCollector polls sql.DB connection pool statistics at a fixed interval
// and updates the corresponding Prometheus metrics.
type DBStatsCollector struct {
	db            *sql.DB
	interval      time.Duration
	lastWaitCount int64
}

func NewDBStatsCollector(db *sql.DB, interval time.Duration) *DBStatsCollector {
	return &DBStatsCollector{db: db, interval: interval}
}

// Run polls db.Stats() on each tick until ctx is cancelled.
func (c *DBStatsCollector) Run(ctx context.Context) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.collect()
		}
	}
}

func (c *DBStatsCollector) collect() {
	stats := c.db.Stats()

	DBConnectionsOpen.Set(float64(stats.OpenConnections))
	DBConnectionsInUse.Set(float64(stats.InUse))
	DBConnectionsIdle.Set(float64(stats.Idle))

	// WaitCount is cumulative — add only the delta since last poll.
	if delta := stats.WaitCount - c.lastWaitCount; delta > 0 {
		DBConnectionsWaited.Add(float64(delta))
		c.lastWaitCount = stats.WaitCount
	}

	DBWaitDuration.Set(stats.WaitDuration.Seconds())
}
