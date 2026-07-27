package service

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/pressly/goose/v3"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"ticket-system/internal/metrics"
	"ticket-system/internal/repository"
	"ticket-system/migrations"
)

// testDB is nil when TEST_DATABASE_URL is not set; integration tests skip in that case.
var testDB *sql.DB

func TestMain(m *testing.M) {
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open DB: %v\n", err)
			os.Exit(1)
		}
		if err = db.Ping(); err != nil {
			fmt.Fprintf(os.Stderr, "ping DB: %v\n", err)
			os.Exit(1)
		}
		if err = applyMigrations(db); err != nil {
			fmt.Fprintf(os.Stderr, "apply migrations: %v\n", err)
			os.Exit(1)
		}
		testDB = db
	}
	code := m.Run()
	if testDB != nil {
		testDB.Close()
	}
	os.Exit(code)
}

// applyMigrations brings the test database to the latest schema using the
// real goose migrations (embedded), so tests always run against the exact
// production schema. Idempotent: no-op when already up to date.
func applyMigrations(db *sql.DB) error {
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.Up(db, ".")
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func skipIfNoDB(t *testing.T) {
	t.Helper()
	if testDB == nil {
		t.Skip("TEST_DATABASE_URL not set — skipping integration test")
	}
}

func truncateAllSvc(t *testing.T) {
	t.Helper()
	_, err := testDB.Exec("TRUNCATE orders, reservations, ticket_stock, activities, users RESTART IDENTITY CASCADE")
	if err != nil {
		t.Fatalf("truncateAll: %v", err)
	}
}

func insertActivitySvc(t *testing.T, totalTickets int) (int64, int64) {
	t.Helper()
	var id int64
	err := testDB.QueryRow(
		`INSERT INTO activities (name) VALUES ($1) RETURNING id`,
		fmt.Sprintf("act-%d", time.Now().UnixNano()),
	).Scan(&id)
	if err != nil {
		t.Fatalf("insertActivity: %v", err)
	}
	var tierID int64
	err = testDB.QueryRow(
		`INSERT INTO ticket_tiers (activity_id, name, price_cents, currency) VALUES ($1, 'General', 0, 'TWD') RETURNING id`,
		id,
	).Scan(&tierID)
	if err != nil {
		t.Fatalf("insertActivity ticket_tiers: %v", err)
	}
	if _, err := testDB.Exec(
		`INSERT INTO ticket_stock (activity_id, tier_id, total_quantity) VALUES ($1, $2, $3)`,
		id, tierID, totalTickets,
	); err != nil {
		t.Fatalf("insertActivity ticket_stock: %v", err)
	}
	return id, tierID
}

func insertUserSvc(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testDB.Exec(
		`INSERT INTO users (id, email, password) VALUES ($1, $2, 'hashed')`,
		id, fmt.Sprintf("user-%s@test.com", id.String()),
	)
	if err != nil {
		t.Fatalf("insertUser: %v", err)
	}
	return id
}

func getReservationStatus(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var status string
	err := testDB.QueryRow(`SELECT status FROM reservations WHERE id = $1`, id).Scan(&status)
	if err != nil {
		t.Fatalf("getReservationStatus(%s): %v", id, err)
	}
	return status
}

func getActiveCount(t *testing.T, actID int64) int {
	t.Helper()
	var count int
	err := testDB.QueryRow(`SELECT active_reservations FROM ticket_stock WHERE activity_id = $1`, actID).Scan(&count)
	if err != nil {
		t.Fatalf("getActiveCount(%d): %v", actID, err)
	}
	return count
}

func newCleanupSvcDB(repo *repository.ReservationRepo, batchSize int) *CleanupService {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewCleanupService(repo, time.Hour, batchSize, 30*time.Second, logger)
}

// ── Integration tests ─────────────────────────────────────────────────────────

// TestCleanupServiceRealDB_NothingToExpire verifies runOnce is a no-op when
// there are no expired reservations.
func TestCleanupServiceRealDB_NothingToExpire(t *testing.T) {
	skipIfNoDB(t)
	truncateAllSvc(t)
	ctx := context.Background()
	repo := repository.NewReservationRepo(testDB)
	svc := newCleanupSvcDB(repo, 10)

	actID, actIDTier := insertActivitySvc(t, 5)
	userID := insertUserSvc(t)
	resID, err := repo.CreateReservation(ctx, actID, actIDTier, userID, 24*time.Hour, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	svc.runOnce(ctx)

	if got := getReservationStatus(t, resID); got != "active" {
		t.Errorf("reservation status = %q, want %q", got, "active")
	}
	if got := getActiveCount(t, actID); got != 1 {
		t.Errorf("active_reservations = %d, want 1", got)
	}
}

// TestCleanupServiceRealDB_ExpiresActiveReservations verifies that expired
// active reservations are transitioned to "expired" and the counter is
// decremented, while non-expired reservations are left untouched.
func TestCleanupServiceRealDB_ExpiresActiveReservations(t *testing.T) {
	skipIfNoDB(t)
	truncateAllSvc(t)
	ctx := context.Background()
	repo := repository.NewReservationRepo(testDB)
	svc := newCleanupSvcDB(repo, 10)

	actID, actIDTier := insertActivitySvc(t, 5)

	// 3 reservations that are already expired (negative TTL).
	var expiredIDs [3]uuid.UUID
	for i := range expiredIDs {
		id, err := repo.CreateReservation(ctx, actID, actIDTier, insertUserSvc(t), -1*time.Second, 1)
		if err != nil {
			t.Fatalf("CreateReservation expired[%d]: %v", i, err)
		}
		expiredIDs[i] = id
	}

	// 1 non-expired reservation that must survive the cleanup.
	activeID, err := repo.CreateReservation(ctx, actID, actIDTier, insertUserSvc(t), 24*time.Hour, 1)
	if err != nil {
		t.Fatalf("CreateReservation active: %v", err)
	}

	svc.runOnce(ctx)

	for i, id := range expiredIDs {
		if got := getReservationStatus(t, id); got != "expired" {
			t.Errorf("expired[%d] status = %q, want %q", i, got, "expired")
		}
	}
	if got := getReservationStatus(t, activeID); got != "active" {
		t.Errorf("active reservation status = %q, want %q", got, "active")
	}
	if got := getActiveCount(t, actID); got != 1 {
		t.Errorf("active_reservations = %d, want 1", got)
	}
}

// TestCleanupServiceRealDB_SkipsConfirmedReservations verifies that confirmed
// reservations are never touched, even when their expires_at is in the past.
func TestCleanupServiceRealDB_SkipsConfirmedReservations(t *testing.T) {
	skipIfNoDB(t)
	truncateAllSvc(t)
	ctx := context.Background()
	repo := repository.NewReservationRepo(testDB)
	svc := newCleanupSvcDB(repo, 10)

	actID, actIDTier := insertActivitySvc(t, 5)

	// Insert a confirmed reservation directly via SQL (bypasses business logic).
	confirmedID := uuid.New()
	_, err := testDB.Exec(`
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at)
		VALUES ($1, $2, $3, $4, 'confirmed', now() - interval '1 hour')
	`, confirmedID, actID, actIDTier, insertUserSvc(t))
	if err != nil {
		t.Fatalf("insert confirmed reservation: %v", err)
	}

	// 1 expired active reservation — this one should be cleaned up.
	expiredID, err := repo.CreateReservation(ctx, actID, actIDTier, insertUserSvc(t), -1*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation expired: %v", err)
	}

	svc.runOnce(ctx)

	if got := getReservationStatus(t, confirmedID); got != "confirmed" {
		t.Errorf("confirmed reservation status = %q, want %q", got, "confirmed")
	}
	if got := getReservationStatus(t, expiredID); got != "expired" {
		t.Errorf("expired reservation status = %q, want %q", got, "expired")
	}
}

// TestCleanupServiceRealDB_MultipleActivities verifies that counters are
// decremented independently for each activity.
func TestCleanupServiceRealDB_MultipleActivities(t *testing.T) {
	skipIfNoDB(t)
	truncateAllSvc(t)
	ctx := context.Background()
	repo := repository.NewReservationRepo(testDB)
	svc := newCleanupSvcDB(repo, 10)

	act1, act1Tier := insertActivitySvc(t, 3)
	act2, act2Tier := insertActivitySvc(t, 3)

	var act1IDs [2]uuid.UUID
	for i := range act1IDs {
		id, err := repo.CreateReservation(ctx, act1, act1Tier, insertUserSvc(t), -1*time.Second, 1)
		if err != nil {
			t.Fatalf("CreateReservation act1[%d]: %v", i, err)
		}
		act1IDs[i] = id
	}

	act2ID, err := repo.CreateReservation(ctx, act2, act2Tier, insertUserSvc(t), -1*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation act2: %v", err)
	}

	svc.runOnce(ctx)

	for i, id := range act1IDs {
		if got := getReservationStatus(t, id); got != "expired" {
			t.Errorf("act1[%d] status = %q, want %q", i, got, "expired")
		}
	}
	if got := getReservationStatus(t, act2ID); got != "expired" {
		t.Errorf("act2 reservation status = %q, want %q", got, "expired")
	}
	if got := getActiveCount(t, act1); got != 0 {
		t.Errorf("act1 active_reservations = %d, want 0", got)
	}
	if got := getActiveCount(t, act2); got != 0 {
		t.Errorf("act2 active_reservations = %d, want 0", got)
	}
}

// TestCleanupServiceRealDB_DriftReconcile verifies that when the
// active_reservations counter is lower than expected, runOnce detects the drift,
// calls ReconcileCounters, and successfully expires the reservations on retry.
func TestCleanupServiceRealDB_DriftReconcile(t *testing.T) {
	skipIfNoDB(t)
	truncateAllSvc(t)
	ctx := context.Background()
	repo := repository.NewReservationRepo(testDB)
	svc := newCleanupSvcDB(repo, 10)

	actID, actIDTier := insertActivitySvc(t, 5)

	// Create 2 expired reservations → active_reservations = 2.
	var resIDs [2]uuid.UUID
	for i := range resIDs {
		id, err := repo.CreateReservation(ctx, actID, actIDTier, insertUserSvc(t), -1*time.Second, 1)
		if err != nil {
			t.Fatalf("CreateReservation[%d]: %v", i, err)
		}
		resIDs[i] = id
	}

	// Corrupt the counter to 1 (actual is 2) to force drift detection.
	// ExpireReservationsBatch will try to decrement by 2, fail (1 < 2),
	// return ErrActiveReservationsDrift, and trigger ReconcileCounters.
	if _, err := testDB.Exec(`UPDATE ticket_stock SET active_reservations = 1 WHERE activity_id = $1`, actID); err != nil {
		t.Fatalf("corrupt counter: %v", err)
	}

	svc.runOnce(ctx)

	for i, id := range resIDs {
		if got := getReservationStatus(t, id); got != "expired" {
			t.Errorf("res[%d] status = %q, want %q", i, got, "expired")
		}
	}
	if got := getActiveCount(t, actID); got != 0 {
		t.Errorf("active_reservations = %d, want 0", got)
	}
}

// TestCleanupServiceRealDB_PoisonedActivityQuarantined is the end-to-end
// regression for the 2026-07-11 live incident (docs/runbook.md section 17):
// an activity whose REAL rows violate the stock invariant (only possible via
// out-of-band writes) has an un-recomputable counter, and used to roll back
// every expire batch containing its rows — wedging expiry system-wide, every
// tick, until manual cleanup. With per-activity reconcile + tick-local
// quarantine, other activities' expired reservations must be processed in
// the SAME tick, and the corruption must be loudly reported via
// counter_reconcile_failed_total.
func TestCleanupServiceRealDB_PoisonedActivityQuarantined(t *testing.T) {
	skipIfNoDB(t)
	truncateAllSvc(t)
	ctx := context.Background()
	repo := repository.NewReservationRepo(testDB)
	svc := newCleanupSvcDB(repo, 10)

	fixedBefore := testutil.ToFloat64(metrics.CounterDriftReconcileTotal)
	failedBefore := testutil.ToFloat64(metrics.CounterReconcileFailedTotal)

	// Poisoned activity: sold out (confirmed == total), then a phantom
	// active+already-expired row injected bypassing the app. Reality is now
	// 1 active + 1 confirmed > 1 total: the counter (0) can never be
	// reconciled to actual (1) under the CHECK constraint, and the expire
	// decrement's guard (active_reservations >= 1) can never pass.
	poisoned, poisonedTier := insertActivitySvc(t, 1)
	if _, err := testDB.Exec(
		`UPDATE ticket_stock SET confirmed_quantity = 1 WHERE activity_id = $1`, poisoned,
	); err != nil {
		t.Fatalf("sell out poisoned activity: %v", err)
	}
	phantom := uuid.New()
	if _, err := testDB.Exec(
		`INSERT INTO reservations (id, activity_id, tier_id, status, expires_at, user_id)
		 VALUES ($1, $2, $3, 'active', now() - interval '1 minute', $4)`,
		phantom, poisoned, poisonedTier, insertUserSvc(t),
	); err != nil {
		t.Fatalf("inject phantom reservation: %v", err)
	}

	// Healthy activity with a genuinely expired reservation.
	healthy, healthyTier := insertActivitySvc(t, 5)
	healthyRes, err := repo.CreateReservation(ctx, healthy, healthyTier, insertUserSvc(t), -1*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation healthy: %v", err)
	}

	svc.runOnce(ctx)

	// The healthy activity must be fully processed in the same tick.
	if got := getReservationStatus(t, healthyRes); got != "expired" {
		t.Errorf("healthy reservation status = %q, want %q", got, "expired")
	}
	if got := getActiveCount(t, healthy); got != 0 {
		t.Errorf("healthy active_reservations = %d, want 0", got)
	}

	// The poisoned activity is quarantined and untouched: expiring its
	// phantom without a matching decrement would hide the corruption.
	if got := getReservationStatus(t, phantom); got != "active" {
		t.Errorf("phantom reservation status = %q, want %q (quarantined for manual surgery)", got, "active")
	}
	if got := getActiveCount(t, poisoned); got != 0 {
		t.Errorf("poisoned active_reservations = %d, want 0 (untouched)", got)
	}
	if delta := testutil.ToFloat64(metrics.CounterReconcileFailedTotal) - failedBefore; delta != 1 {
		t.Errorf("counter_reconcile_failed_total delta = %v, want 1", delta)
	}
	if delta := testutil.ToFloat64(metrics.CounterDriftReconcileTotal) - fixedBefore; delta != 0 {
		t.Errorf("counter_drift_reconcile_total delta = %v, want 0 (nothing fixable here)", delta)
	}
}

// TestCleanupServiceRealDB_TickThroughput measures what one tick actually
// reclaims and what it costs, because the quoted ceiling is arithmetic rather
// than a measurement.
//
// CleanupService's capacity is described as maxBatchesPerTick(10) ×
// CLEANUP_BATCH_SIZE(100) per CLEANUP_INTERVAL(5s) = 200 rows/sec per pod. That
// assumes a batch is free, and a tick has a second limit: it abandons the loop
// at CLEANUP_RUN_TIMEOUT(4s). Whichever binds first is the real ceiling, and
// the gap between them is headroom the hardcoded batch count cannot use.
//
// Reported rather than asserted — this is a capacity measurement, and a
// threshold here would fail on whatever machine happens to be slower rather
// than telling anyone something true. Run with -v to read it.
func TestCleanupServiceRealDB_TickThroughput(t *testing.T) {
	skipIfNoDB(t)
	truncateAllSvc(t)
	ctx := context.Background()
	repo := repository.NewReservationRepo(testDB)

	const (
		batchSize = 100
		backlog   = 5000 // far more than one tick can drain, so the tick runs full
	)
	actID, tierID := insertActivitySvc(t, backlog)

	if _, err := testDB.Exec(`
		INSERT INTO users (id, email, password)
		SELECT gen_random_uuid(), 'tickbench-' || g || '@test.com', 'x'
		FROM generate_series(1, $1) g
	`, backlog); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := testDB.Exec(`
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at, quantity)
		SELECT gen_random_uuid(), $1, $2, u.id, 'active', now() - interval '1 minute', 1
		FROM users u WHERE u.email LIKE 'tickbench-%'
	`, actID, tierID); err != nil {
		t.Fatalf("seed reservations: %v", err)
	}
	if _, err := testDB.Exec(
		`UPDATE ticket_stock SET active_reservations = $3 WHERE activity_id = $1 AND tier_id = $2`,
		actID, tierID, backlog,
	); err != nil {
		t.Fatalf("seed stock counter: %v", err)
	}

	svc := newCleanupSvcDB(repo, batchSize)

	before := getActiveCount(t, actID)
	start := time.Now()
	svc.runOnce(ctx)
	elapsed := time.Since(start)
	reclaimed := before - getActiveCount(t, actID)

	// CLEANUP_INTERVAL in production; the service under test uses time.Hour so
	// the ticker never fires during the measurement.
	const prodInterval = 5 * time.Second
	const prodRunTimeout = 4 * time.Second

	t.Logf("tick reclaimed %d rows in %v", reclaimed, elapsed.Round(time.Millisecond))
	t.Logf("  per-row cost      : %v", (elapsed / time.Duration(max(reclaimed, 1))).Round(time.Microsecond))
	t.Logf("  duty cycle        : %.1f%% of the %v tick interval", 100*elapsed.Seconds()/prodInterval.Seconds(), prodInterval)
	t.Logf("  run-timeout budget: %.1f%% of %v used", 100*elapsed.Seconds()/prodRunTimeout.Seconds(), prodRunTimeout)
	t.Logf("  sustained rate    : %.0f rows/sec per pod (%d rows every %v)", float64(reclaimed)/prodInterval.Seconds(), reclaimed, prodInterval)
	if elapsed > 0 {
		t.Logf("  rows the run-timeout would allow: %.0f (%.1fx the hardcoded batch cap)",
			float64(reclaimed)*prodRunTimeout.Seconds()/elapsed.Seconds(),
			prodRunTimeout.Seconds()/elapsed.Seconds())
	}
}
