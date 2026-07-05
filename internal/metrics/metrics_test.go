package metrics

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	_ "github.com/lib/pq"
)

// TestRegistryGathers is the registration smoke test: a duplicate or invalid
// metric registration would panic at package init or surface as a Gather
// error, so a clean Gather proves the whole metric set is well-formed.
func TestRegistryGathers(t *testing.T) {
	mfs, err := Registry.Gather()
	if err != nil {
		t.Fatalf("Registry.Gather: %v", err)
	}
	if len(mfs) == 0 {
		t.Fatal("expected at least one registered metric family")
	}
}

// TestDBStatsCollector_Collect verifies one collect pass populates the pool
// gauges. db.Stats() works without a live database, so no DB is required.
func TestDBStatsCollector_Collect(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://x:x@localhost:1/na?sslmode=disable")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	c := NewDBStatsCollector(db, time.Second)
	c.collect()

	if v := testutil.ToFloat64(DBConnectionsOpen); v != 0 {
		t.Errorf("expected 0 open connections on an unused pool, got %v", v)
	}
	if v := testutil.ToFloat64(DBConnectionsIdle); v != 0 {
		t.Errorf("expected 0 idle connections on an unused pool, got %v", v)
	}
}

// TestDBStatsCollector_RunStopsOnCancel verifies the polling loop honors
// context cancellation.
func TestDBStatsCollector_RunStopsOnCancel(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://x:x@localhost:1/na?sslmode=disable")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan struct{})
	go func() {
		NewDBStatsCollector(db, 10*time.Millisecond).Run(ctx)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
}
