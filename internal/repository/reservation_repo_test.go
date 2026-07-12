// Integration tests for ReservationRepo.
//
// Prerequisites:
//   - A reachable PostgreSQL database; TestMain applies the goose migrations.
//   - Set TEST_DATABASE_URL before running, e.g.:
//     TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5432/ticketdb_test?sslmode=disable
//
// Run:
//
//	TEST_DATABASE_URL=... go test -race -v ./internal/repository/...
package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/pressly/goose/v3"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
	"ticket-system/migrations"
)

var testDB *sql.DB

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

func TestMain(m *testing.M) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "Skipping repository integration tests: TEST_DATABASE_URL not set")
		os.Exit(0)
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("sql.Open: %v", err)
	}
	// Bounded pool, shared for the whole package's test run: several tests
	// in this package (and payment_repo_test.go, same binary) drive 100+
	// concurrent goroutines against testDB. An unbounded pool lets those
	// spikes approach the test Postgres container's max_connections (100),
	// and a temporary per-test limit doesn't help either -- connections it
	// opens can stay idle-but-open past that test, eating into the next
	// high-concurrency test's headroom. One permanent, conservative cap
	// avoids both.
	db.SetMaxOpenConns(50)
	if err := db.Ping(); err != nil {
		log.Fatalf("db.Ping: %v", err)
	}
	if err := applyMigrations(db); err != nil {
		log.Fatalf("apply migrations: %v", err)
	}

	testDB = db
	code := m.Run()
	db.Close()
	os.Exit(code)
}

// truncateAll removes all rows between test cases.
func truncateAll(t *testing.T) {
	t.Helper()
	if _, err := testDB.Exec("TRUNCATE payments, orders, reservations, ticket_stock, activities, refresh_tokens, users RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("truncateAll: %v", err)
	}
}

// insertActivity inserts a test activity and returns its ID.
func insertActivity(t *testing.T, totalTickets int) int64 {
	t.Helper()
	var id int64
	err := testDB.QueryRow(
		`INSERT INTO activities (name) VALUES ($1) RETURNING id`,
		fmt.Sprintf("test-%d", time.Now().UnixNano()),
	).Scan(&id)
	if err != nil {
		t.Fatalf("insertActivity: %v", err)
	}
	if _, err := testDB.Exec(
		`INSERT INTO ticket_stock (activity_id, total_quantity) VALUES ($1, $2)`,
		id, totalTickets,
	); err != nil {
		t.Fatalf("insertActivity ticket_stock: %v", err)
	}
	return id
}

// insertUser creates a test user and returns its UUID.
func insertUser(t *testing.T) uuid.UUID {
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

func newRepo() *repository.ReservationRepo {
	return repository.NewReservationRepo(testDB)
}

// ── CreateReservation ─────────────────────────────────────────────────────────

func TestCreateReservation_Basic(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	id, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id == uuid.Nil {
		t.Fatal("expected non-nil UUID")
	}

	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 1 {
		t.Errorf("expected active_reservations=1, got %d", active)
	}

	var status string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", id).Scan(&status)
	if status != "active" {
		t.Errorf("expected status='active', got %q", status)
	}
}

func TestCreateReservation_SoldOut(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 1)
	user1 := insertUser(t)
	user2 := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	_, err := repo.CreateReservation(ctx, activityID, user1, 30*time.Second)
	if err != nil {
		t.Fatalf("first reservation failed: %v", err)
	}

	_, err = repo.CreateReservation(ctx, activityID, user2, 30*time.Second)
	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Fatalf("expected ErrSoldOut, got %v", err)
	}
}

func TestCreateReservation_AlreadyPurchased(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Create and confirm a reservation for this user
	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("first reservation: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, resID, userID); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	// Second reservation for same user+activity must fail
	_, err = repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if !errors.Is(err, appErr.ErrAlreadyPurchased) {
		t.Errorf("expected ErrAlreadyPurchased, got %v", err)
	}
}

func TestCreateReservation_DuplicateActiveReservation(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// First reservation (still active, not confirmed)
	_, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("first reservation: %v", err)
	}

	// Second reservation for same user+activity must fail even without confirming
	_, err = repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if !errors.Is(err, appErr.ErrAlreadyPurchased) {
		t.Errorf("expected ErrAlreadyPurchased for duplicate active reservation, got %v", err)
	}
}

func TestCreateReservation_BannedUser(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t) // starts active
	repo := newRepo()
	ctx := context.Background()

	// Simulate admin banning the user before CreateReservation.
	if _, err := testDB.Exec(`UPDATE users SET status = 'banned' WHERE id = $1`, userID); err != nil {
		t.Fatalf("ban user: %v", err)
	}

	_, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if !errors.Is(err, appErr.ErrUserBanned) {
		t.Errorf("expected ErrUserBanned, got %v", err)
	}

	// No reservation should have been created.
	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 0 {
		t.Errorf("expected active_reservations=0, got %d", active)
	}
}

// ── ConfirmReservation ────────────────────────────────────────────────────────

func TestConfirmReservation_Basic(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if err := repo.ConfirmReservation(ctx, reservationID, userID); err != nil {
		t.Fatalf("ConfirmReservation: %v", err)
	}

	var confirmed, active int
	testDB.QueryRow(
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmed, &active)
	if confirmed != 1 {
		t.Errorf("expected confirmed_quantity=1, got %d", confirmed)
	}
	if active != 0 {
		t.Errorf("expected active_reservations=0, got %d", active)
	}

	var orderCount int
	testDB.QueryRow("SELECT COUNT(*) FROM orders WHERE reservation_id = $1", reservationID).Scan(&orderCount)
	if orderCount != 1 {
		t.Errorf("expected 1 order, got %d", orderCount)
	}
}

// TestConfirmReservation_SnapshotsAmountAtConfirmTime verifies the order's
// amount_cents/currency are captured once at confirm time and never change
// afterward, even if the activity's price is edited later (R-09).
func TestConfirmReservation_SnapshotsAmountAtConfirmTime(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	if _, err := testDB.Exec(`UPDATE activities SET price_cents = 150000, currency = 'TWD' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("set price: %v", err)
	}
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, reservationID, userID); err != nil {
		t.Fatalf("ConfirmReservation: %v", err)
	}

	var amountCents int64
	var currency string
	if err := testDB.QueryRow(
		"SELECT amount_cents, currency FROM orders WHERE reservation_id = $1", reservationID,
	).Scan(&amountCents, &currency); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if amountCents != 150000 || currency != "TWD" {
		t.Fatalf("expected snapshotted 150000/TWD, got %d/%q", amountCents, currency)
	}

	// Change the activity's price AFTER the order exists.
	if _, err := testDB.Exec(`UPDATE activities SET price_cents = 999999 WHERE id = $1`, activityID); err != nil {
		t.Fatalf("change price: %v", err)
	}

	var amountAfter int64
	testDB.QueryRow("SELECT amount_cents FROM orders WHERE reservation_id = $1", reservationID).Scan(&amountAfter)
	if amountAfter != 150000 {
		t.Errorf("order amount must stay snapshotted, got %d after activity price changed", amountAfter)
	}
}

// TestConfirmReservation_Expired uses a negative TTL to produce an already-
// expired reservation (expires_at = now() - 1 second).
func TestConfirmReservation_Expired(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, -1*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	err = repo.ConfirmReservation(ctx, reservationID, userID)
	if !errors.Is(err, appErr.ErrReservationExpired) {
		t.Fatalf("expected ErrReservationExpired, got %v", err)
	}
}

// TestConfirmReservation_WrongUser verifies ownership enforcement.
func TestConfirmReservation_WrongUser(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	owner := insertUser(t)
	other := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, owner, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	err = repo.ConfirmReservation(ctx, resID, other)
	if !errors.Is(err, appErr.ErrForbidden) {
		t.Errorf("expected ErrForbidden (ownership mismatch), got %v", err)
	}
}

// TestConfirmReservation_AlreadyConfirmed: second confirm should fail because
// the reservation status is no longer 'active'.
func TestConfirmReservation_AlreadyConfirmed(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, _ := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)

	if err := repo.ConfirmReservation(ctx, reservationID, userID); err != nil {
		t.Fatalf("first confirm: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, reservationID, userID); err == nil {
		t.Fatal("expected error on second confirm, got nil")
	}
}

func TestConfirmReservation_BannedUser(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t) // starts active
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	// Simulate admin banning the user after reservation but before confirm.
	if _, err := testDB.Exec(`UPDATE users SET status = 'banned' WHERE id = $1`, userID); err != nil {
		t.Fatalf("ban user: %v", err)
	}

	err = repo.ConfirmReservation(ctx, resID, userID)
	if !errors.Is(err, appErr.ErrUserBanned) {
		t.Errorf("expected ErrUserBanned, got %v", err)
	}
}

// TestConfirmReservation_OrderIdempotent verifies ON CONFLICT DO NOTHING.
func TestConfirmReservation_OrderIdempotent(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, _ := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	repo.ConfirmReservation(ctx, reservationID, userID)

	var amountBefore int64
	testDB.QueryRow("SELECT amount_cents FROM orders WHERE reservation_id = $1", reservationID).Scan(&amountBefore)

	// A second INSERT with the same reservation_id must be silently ignored.
	_, err := testDB.Exec(`
		INSERT INTO orders (reservation_id, activity_id, user_id, status, amount_cents, currency)
		VALUES ($1, $2, $3, 'created', 999999, 'USD')
		ON CONFLICT (reservation_id) DO NOTHING
	`, reservationID, activityID, userID)
	if err != nil {
		t.Fatalf("idempotent insert: %v", err)
	}

	var count int
	testDB.QueryRow("SELECT COUNT(*) FROM orders WHERE reservation_id = $1", reservationID).Scan(&count)
	if count != 1 {
		t.Errorf("expected exactly 1 order, got %d", count)
	}

	var amountAfter int64
	testDB.QueryRow("SELECT amount_cents FROM orders WHERE reservation_id = $1", reservationID).Scan(&amountAfter)
	if amountAfter != amountBefore {
		t.Errorf("expected conflicting insert to leave amount_cents unchanged (%d), got %d", amountBefore, amountAfter)
	}
}

// ── ExpireReservationsBatch ───────────────────────────────────────────────────

func TestExpireReservationsBatch_Basic(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	repo := newRepo()
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		u := insertUser(t)
		if _, err := repo.CreateReservation(ctx, activityID, u, -1*time.Second); err != nil {
			t.Fatalf("CreateReservation[%d]: %v", i, err)
		}
	}

	n, err := repo.ExpireReservationsBatch(ctx, 100, nil)
	if err != nil {
		t.Fatalf("ExpireReservationsBatch: %v", err)
	}
	if n != 3 {
		t.Errorf("expected 3 expired, got %d", n)
	}

	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 0 {
		t.Errorf("expected active_reservations=0, got %d", active)
	}

	var expiredCount int
	testDB.QueryRow("SELECT COUNT(*) FROM reservations WHERE status = 'expired'").Scan(&expiredCount)
	if expiredCount != 3 {
		t.Errorf("expected 3 rows with status='expired', got %d", expiredCount)
	}
}

func TestExpireReservationsBatch_DoesNotTouchConfirmed(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	u1, u2, u3 := insertUser(t), insertUser(t), insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Confirm 1 ticket (normal TTL).
	validID, _ := repo.CreateReservation(ctx, activityID, u1, 30*time.Second)
	repo.ConfirmReservation(ctx, validID, u1)

	// Add 2 expired active reservations.
	repo.CreateReservation(ctx, activityID, u2, -1*time.Second)
	repo.CreateReservation(ctx, activityID, u3, -1*time.Second)

	n, err := repo.ExpireReservationsBatch(ctx, 100, nil)
	if err != nil {
		t.Fatalf("ExpireReservationsBatch: %v", err)
	}
	if n != 2 {
		t.Errorf("expected 2 expired, got %d", n)
	}

	var status string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", validID).Scan(&status)
	if status != "confirmed" {
		t.Errorf("confirmed reservation must remain confirmed, got %q", status)
	}
}

func TestExpireReservationsBatch_ZeroLimit(t *testing.T) {
	truncateAll(t)
	repo := newRepo()
	n, err := repo.ExpireReservationsBatch(context.Background(), 0, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0, got %d", n)
	}
}

func TestExpireReservationsBatch_NothingToExpire(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Active reservation with a valid TTL – must NOT be expired.
	repo.CreateReservation(ctx, activityID, userID, 30*time.Second)

	n, err := repo.ExpireReservationsBatch(ctx, 100, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0, got %d", n)
	}
}

// TestExpireReservationsBatch_AlsoExpiresOrder is the R-12 payment-timeout
// acceptance criterion: a reservation with a pending_payment order (from
// Checkout) that lapses must have that order marked expired in the same
// transaction — no new worker, the existing batch cascades to orders too.
func TestExpireReservationsBatch_AlsoExpiresOrder(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	checkout, err := repo.Checkout(ctx, resID, userID, 5*time.Minute, nil)
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}

	if _, err := testDB.Exec("UPDATE reservations SET expires_at = now() - interval '1 second' WHERE id = $1", resID); err != nil {
		t.Fatalf("force expiry: %v", err)
	}

	n, err := repo.ExpireReservationsBatch(ctx, 100, nil)
	if err != nil {
		t.Fatalf("ExpireReservationsBatch: %v", err)
	}
	if n != 1 {
		t.Errorf("expected 1 expired, got %d", n)
	}

	var reservationStatus string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", resID).Scan(&reservationStatus)
	if reservationStatus != "expired" {
		t.Errorf("expected reservation expired, got %q", reservationStatus)
	}

	var orderStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", checkout.OrderID).Scan(&orderStatus)
	if orderStatus != "expired" {
		t.Errorf("expected order expired, got %q", orderStatus)
	}
}

// ── Concurrency / Oversell Protection ────────────────────────────────────────

// TestConcurrentCreateReservation_NoOverselling is the primary correctness test.
// 100 goroutines (each with a unique user) compete for 10 tickets.
func TestConcurrentCreateReservation_NoOverselling(t *testing.T) {
	truncateAll(t)

	const totalTickets = 10
	const goroutines = 100

	activityID := insertActivity(t, totalTickets)
	repo := newRepo()
	ctx := context.Background()

	// Pre-create users so we don't race on insertUser inside goroutines.
	users := make([]uuid.UUID, goroutines)
	for i := range users {
		users[i] = insertUser(t)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var successCount int

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(uid uuid.UUID) {
			defer wg.Done()
			_, err := repo.CreateReservation(ctx, activityID, uid, 30*time.Second)
			if err == nil {
				mu.Lock()
				successCount++
				mu.Unlock()
			}
		}(users[i])
	}
	wg.Wait()

	var active, confirmed, total int
	testDB.QueryRow(
		"SELECT total_quantity, confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1",
		activityID,
	).Scan(&total, &confirmed, &active)

	if active+confirmed > total {
		t.Errorf("OVERSELL: active=%d + confirmed=%d > total=%d", active, confirmed, total)
	}
	if successCount > totalTickets {
		t.Errorf("more calls succeeded (%d) than total tickets (%d)", successCount, totalTickets)
	}
	t.Logf("tickets=%d  succeeded=%d  active=%d  confirmed=%d", total, successCount, active, confirmed)
}

// TestCreateReservation_ConcurrentBlockedUpdate_NoStaleAvailabilityCheck is a
// deterministic (not timing-luck) reproduction of a race the availability
// check must not have: a transaction blocked on another's row lock must not
// pass a stale check once unblocked. This is the exact scenario that proved
// the old COUNT(*)-subquery form unsafe — PostgreSQL's EvalPlanQual, on
// re-checking the WHERE clause for an UPDATE that had to wait on a
// concurrent writer's row lock, does not force a fresh read of a correlated
// subquery against a different table, so it could see a stale count and let
// active_reservations exceed the CHECK constraint (caught by Postgres, but
// surfaced as a raw 500 instead of a clean ErrSoldOut). See Decision 27.
func TestCreateReservation_ConcurrentBlockedUpdate_NoStaleAvailabilityCheck(t *testing.T) {
	truncateAll(t)

	activityID := insertActivity(t, 2) // total_quantity=2
	existingUser := insertUser(t)
	blockerUser := insertUser(t)
	victimUser := insertUser(t)

	// Pre-existing active reservation leaves exactly 1 slot.
	if _, err := testDB.Exec(
		`INSERT INTO reservations (id, activity_id, user_id, status, expires_at)
		 VALUES ($1, $2, $3, 'active', now() + interval '5 minutes')`,
		uuid.New(), activityID, existingUser,
	); err != nil {
		t.Fatalf("seed existing reservation: %v", err)
	}
	if _, err := testDB.Exec(
		`UPDATE ticket_stock SET active_reservations = 1 WHERE activity_id = $1`, activityID,
	); err != nil {
		t.Fatalf("seed active_reservations: %v", err)
	}

	repo := newRepo()
	ctx := context.Background()

	// Blocker: runs CreateReservation's exact conditional UPDATE directly
	// (not through the repo) so the test controls exactly when it commits,
	// forcing the victim call below to block on the same row lock.
	tx, err := testDB.Begin()
	if err != nil {
		t.Fatalf("begin blocker tx: %v", err)
	}
	var newActive int
	err = tx.QueryRow(`
		UPDATE ticket_stock
		SET active_reservations = active_reservations + 1
		WHERE activity_id = $1
		  AND (total_quantity - confirmed_quantity - active_reservations) > 0
		RETURNING active_reservations
	`, activityID).Scan(&newActive)
	if err != nil {
		t.Fatalf("blocker update: %v", err)
	}

	blockerDone := make(chan struct{})
	go func() {
		defer close(blockerDone)
		if _, err := tx.Exec(`SELECT pg_sleep(1)`); err != nil {
			t.Errorf("blocker sleep: %v", err)
			return
		}
		if _, err := tx.Exec(
			`INSERT INTO reservations (id, activity_id, user_id, status, expires_at)
			 VALUES ($1, $2, $3, 'active', now() + interval '5 minutes')`,
			uuid.New(), activityID, blockerUser,
		); err != nil {
			t.Errorf("blocker insert: %v", err)
			return
		}
		if err := tx.Commit(); err != nil {
			t.Errorf("blocker commit: %v", err)
		}
	}()

	// The row lock is already held (acquired synchronously above); this just
	// gives the background goroutine a moment to start its pg_sleep.
	time.Sleep(100 * time.Millisecond)

	// Victim: the real CreateReservation call. It must block on the
	// blocker's row lock and, once unblocked, see a fresh (not stale)
	// availability check -- the fix under test.
	_, err = repo.CreateReservation(ctx, activityID, victimUser, 30*time.Second)

	<-blockerDone

	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Fatalf("expected ErrSoldOut once the real slot was taken by the blocker, got %v", err)
	}

	var active, confirmed, total int
	testDB.QueryRow(
		"SELECT total_quantity, confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1",
		activityID,
	).Scan(&total, &confirmed, &active)
	if active+confirmed > total {
		t.Fatalf("OVERSELL: active=%d + confirmed=%d > total=%d", active, confirmed, total)
	}
	if active != 2 {
		t.Fatalf("expected exactly 2 active reservations (existing + blocker), got %d", active)
	}
}

// TestCreateReservation_HighConcurrency_SingleActivity_NoOversell is R-16's
// own acceptance criterion: 500 concurrent callers racing for a modest
// ticket pool on one activity, stress-testing the counter-based availability
// check (not the COUNT(*) form the smaller TestConcurrentCreateReservation_
// NoOverselling above already covered at 100 goroutines).
func TestCreateReservation_HighConcurrency_SingleActivity_NoOversell(t *testing.T) {
	truncateAll(t)

	const totalTickets = 20
	const goroutines = 500

	activityID := insertActivity(t, totalTickets)
	repo := newRepo()
	ctx := context.Background()

	// 500 concurrent callers share testDB's package-wide bounded pool (see
	// TestMain) -- excess callers queue for a connection rather than each
	// trying to open their own, mirroring how production actually runs
	// (DB_MAX_OPEN_CONNS, default 25).
	users := make([]uuid.UUID, goroutines)
	for i := range users {
		users[i] = insertUser(t)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var successCount int
	var unexpectedErrs int

	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(uid uuid.UUID) {
			defer wg.Done()
			<-start
			_, err := repo.CreateReservation(ctx, activityID, uid, 30*time.Second)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successCount++
			} else if !errors.Is(err, appErr.ErrSoldOut) {
				unexpectedErrs++
				t.Logf("unexpected error: %v", err)
			}
		}(users[i])
	}
	close(start)
	wg.Wait()

	var active, confirmed, total int
	testDB.QueryRow(
		"SELECT total_quantity, confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1",
		activityID,
	).Scan(&total, &confirmed, &active)

	if active+confirmed > total {
		t.Errorf("OVERSELL: active=%d + confirmed=%d > total=%d", active, confirmed, total)
	}
	if successCount != totalTickets {
		t.Errorf("expected exactly %d successful reservations, got %d", totalTickets, successCount)
	}
	if unexpectedErrs > 0 {
		t.Errorf("%d callers got an error other than ErrSoldOut (this is exactly the regression this test guards against)", unexpectedErrs)
	}
	t.Logf("goroutines=%d tickets=%d succeeded=%d unexpectedErrs=%d active=%d confirmed=%d", goroutines, total, successCount, unexpectedErrs, active, confirmed)
}

// TestConcurrentConfirmReservation_NoOverselling creates N reservations then
// confirms all concurrently; confirmed_tickets must not exceed total_tickets.
func TestConcurrentConfirmReservation_NoOverselling(t *testing.T) {
	truncateAll(t)

	const totalTickets = 5

	activityID := insertActivity(t, totalTickets)
	repo := newRepo()
	ctx := context.Background()

	type resEntry struct {
		id     uuid.UUID
		userID uuid.UUID
	}
	entries := make([]resEntry, totalTickets)
	for i := 0; i < totalTickets; i++ {
		uid := insertUser(t)
		id, err := repo.CreateReservation(ctx, activityID, uid, 30*time.Second)
		if err != nil {
			t.Fatalf("CreateReservation[%d]: %v", i, err)
		}
		entries[i] = resEntry{id: id, userID: uid}
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var confirmOK int

	for _, e := range entries {
		wg.Add(1)
		go func(e resEntry) {
			defer wg.Done()
			if err := repo.ConfirmReservation(ctx, e.id, e.userID); err == nil {
				mu.Lock()
				confirmOK++
				mu.Unlock()
			}
		}(e)
	}
	wg.Wait()

	var confirmed, total int
	testDB.QueryRow(
		"SELECT total_quantity, confirmed_quantity FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&total, &confirmed)

	if confirmed > total {
		t.Errorf("OVERSELL: confirmed=%d > total=%d", confirmed, total)
	}
	t.Logf("tickets=%d  confirmOK=%d  confirmed_in_db=%d", total, confirmOK, confirmed)
}

// TestConcurrentConfirm_SameReservation fires N goroutines all trying to
// confirm the same reservation; exactly one should succeed and DB state must
// reflect confirmed_quantity == 1.
func TestConcurrentConfirm_SameReservation(t *testing.T) {
	truncateAll(t)

	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	const goroutines = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	var successCount int

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := repo.ConfirmReservation(ctx, reservationID, userID); err == nil {
				mu.Lock()
				successCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if successCount != 1 {
		t.Errorf("expected exactly 1 success, got %d", successCount)
	}

	var confirmed int
	testDB.QueryRow(
		"SELECT confirmed_quantity FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmed)
	if confirmed != 1 {
		t.Errorf("expected confirmed_quantity=1, got %d", confirmed)
	}
}

// TestConcurrentCancelAndConfirm_SameReservation races cancel and confirm
// goroutines on the same reservation; exactly one must win and the reservation
// must end in a terminal state ('confirmed' or 'cancelled').
func TestConcurrentCancelAndConfirm_SameReservation(t *testing.T) {
	truncateAll(t)

	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	const goroutinesPerSide = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	var successCount int

	for i := 0; i < goroutinesPerSide; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := repo.ConfirmReservation(ctx, reservationID, userID); err == nil {
				mu.Lock()
				successCount++
				mu.Unlock()
			}
		}()
		go func() {
			defer wg.Done()
			if err := repo.CancelReservation(ctx, reservationID, userID); err == nil {
				mu.Lock()
				successCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if successCount != 1 {
		t.Errorf("expected exactly 1 success, got %d", successCount)
	}

	var status string
	testDB.QueryRow(
		"SELECT status FROM reservations WHERE id = $1", reservationID,
	).Scan(&status)
	if status != "confirmed" && status != "cancelled" {
		t.Errorf("expected terminal status, got %q", status)
	}

	var confirmed, active, total int
	testDB.QueryRow(
		"SELECT confirmed_quantity, active_reservations, total_quantity FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmed, &active, &total)
	if confirmed+active > total {
		t.Errorf("counter overflow: confirmed=%d active=%d total=%d", confirmed, active, total)
	}
}

// TestCreateReservation_NoOversellWithDriftedCounter verifies that the
// availability check uses the real reservation row count rather than the
// denormalized active_reservations counter.
//
// Setup: 1 total ticket, 1 active reservation row already exists, but the
// counter is manually zeroed to simulate drift. Without the COUNT-based check
// a second reservation would succeed (counter=0 → "space available") causing
// an oversell. With the fix it must fail with ErrSoldOut.
// TestCreateReservation_DriftedCounterTooHigh_UndersellsNotOversells covers
// the one drift direction the counter-based check (Decision 27) still must
// be safe against: if active_reservations somehow reads ABOVE the true
// count, the availability check becomes more conservative than reality, not
// less -- undersell, never oversell. This replaces the pre-Decision-27
// version of this test, which asserted the opposite direction (counter
// drifted BELOW the true count) was also caught here, using the ground-truth
// COUNT(*) the old query ran. That guarantee was intentionally given up at
// this layer as part of the switch to a counter-based check -- it is not an
// oversight. Under-counting is now the periodic ReconcileCounters job's
// responsibility (see TestReconcileCounters_FixesDrift), not CreateReservation's.
func TestCreateReservation_DriftedCounterTooHigh_UndersellsNotOversells(t *testing.T) {
	truncateAll(t)

	activityID := insertActivity(t, 1) // one real ticket
	newUser := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Simulate positive drift: the counter says the one ticket is already
	// taken, even though zero reservation rows actually exist.
	if _, err := testDB.Exec(
		"UPDATE ticket_stock SET active_reservations = 1 WHERE activity_id = $1", activityID,
	); err != nil {
		t.Fatalf("simulate positive drift: %v", err)
	}

	_, err := repo.CreateReservation(ctx, activityID, newUser, 30*time.Second)
	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Errorf("expected ErrSoldOut (undersell, the safe direction) with an over-counted drifted counter, got %v", err)
	}

	var activeRows int
	testDB.QueryRow(
		"SELECT COUNT(*) FROM reservations WHERE activity_id = $1 AND status = 'active'", activityID,
	).Scan(&activeRows)
	if activeRows != 0 {
		t.Errorf("expected 0 active reservation rows (rejected), got %d", activeRows)
	}
}

// ── ReconcileCounters ─────────────────────────────────────────────────────────

func TestReconcileCounters_NoWork(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	n, failed, err := newRepo().ReconcileCounters(ctx)
	if err != nil {
		t.Fatalf("ReconcileCounters: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0 corrected, got %d", n)
	}
	if len(failed) != 0 {
		t.Errorf("expected no failed activities, got %v", failed)
	}
}

func TestReconcileCounters_FixesDrift(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	// Use 100 tickets so we can set active_reservations = 5 without violating constraints.
	activityID := insertActivity(t, 100)

	// Artificially set counter to a value > actual active reservations (drift scenario).
	// Must satisfy: active_reservations + confirmed_quantity <= total_quantity.
	if _, err := testDB.Exec(
		"UPDATE ticket_stock SET active_reservations = 5 WHERE activity_id = $1", activityID,
	); err != nil {
		t.Fatalf("simulate drift: %v", err)
	}

	n, failed, err := newRepo().ReconcileCounters(ctx)
	if err != nil {
		t.Fatalf("ReconcileCounters: %v", err)
	}
	if n != 1 {
		t.Errorf("expected 1 activity corrected, got %d", n)
	}
	if len(failed) != 0 {
		t.Errorf("expected no failed activities, got %v", failed)
	}

	// Counter should now reflect actual active reservation count (0).
	var counter int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&counter)
	if counter != 0 {
		t.Errorf("expected counter corrected to 0, got %d", counter)
	}
}

func TestReconcileCounters_InSyncActivitiesNotUpdated(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()

	// Create a real active reservation so counter is correctly 1.
	if _, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second); err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	// Counter should already be in sync (=1), so ReconcileCounters returns 0.
	n, failed, err := repo.ReconcileCounters(ctx)
	if err != nil {
		t.Fatalf("ReconcileCounters: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0 corrected (already in sync), got %d", n)
	}
	if len(failed) != 0 {
		t.Errorf("expected no failed activities, got %v", failed)
	}
}

// TestReconcileCounters_PoisonedActivityDoesNotBlockOthers is the permanent
// regression test for the live incident of 2026-07-11 (docs/runbook.md
// section 17): an activity whose REAL rows violate the stock invariant
// (possible only via out-of-band writes — the app can't create this state)
// makes its counter un-recomputable under the CHECK constraint. The old
// all-activities single UPDATE rolled back entirely, wedging reconciliation
// for every healthy activity too. Per-activity isolation must fix the
// healthy one and report the poisoned one, not fail wholesale.
func TestReconcileCounters_PoisonedActivityDoesNotBlockOthers(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	poisoned := insertActivity(t, 1) // total_quantity = 1
	healthy := insertActivity(t, 100)
	userID := insertUser(t)

	// Sell out the poisoned activity, then inject a phantom active row
	// bypassing the app: reality is now 1 active + 1 confirmed > 1 total,
	// so no counter value can represent it.
	if _, err := testDB.Exec(
		"UPDATE ticket_stock SET confirmed_quantity = 1 WHERE activity_id = $1", poisoned,
	); err != nil {
		t.Fatalf("sell out poisoned activity: %v", err)
	}
	if _, err := testDB.Exec(
		`INSERT INTO reservations (id, activity_id, status, expires_at, user_id)
		 VALUES ($1, $2, 'active', now() - interval '1 minute', $3)`,
		uuid.New(), poisoned, userID,
	); err != nil {
		t.Fatalf("inject phantom reservation: %v", err)
	}

	// Plain fixable drift on the healthy activity: counter 5, actual 0.
	if _, err := testDB.Exec(
		"UPDATE ticket_stock SET active_reservations = 5 WHERE activity_id = $1", healthy,
	); err != nil {
		t.Fatalf("simulate healthy drift: %v", err)
	}

	fixed, failed, err := newRepo().ReconcileCounters(ctx)
	if err != nil {
		t.Fatalf("ReconcileCounters: %v", err)
	}
	if fixed != 1 {
		t.Errorf("expected 1 activity fixed (the healthy one), got %d", fixed)
	}
	if len(failed) != 1 || failed[0] != poisoned {
		t.Errorf("expected failed=[%d], got %v", poisoned, failed)
	}

	var healthyCounter, poisonedCounter int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", healthy).Scan(&healthyCounter)
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", poisoned).Scan(&poisonedCounter)
	if healthyCounter != 0 {
		t.Errorf("healthy activity counter: expected corrected to 0, got %d", healthyCounter)
	}
	if poisonedCounter != 0 {
		t.Errorf("poisoned activity counter: expected untouched (0), got %d", poisonedCounter)
	}
}

// ── ExpireReservationsBatch exclusion ─────────────────────────────────────────

func TestExpireReservationsBatch_ExcludesActivities(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newRepo()

	actA := insertActivity(t, 10)
	actB := insertActivity(t, 10)

	// One pre-expired reservation on each activity (negative TTL idiom).
	resA, err := repo.CreateReservation(ctx, actA, insertUser(t), -1*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation A: %v", err)
	}
	resB, err := repo.CreateReservation(ctx, actB, insertUser(t), -1*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation B: %v", err)
	}

	n, err := repo.ExpireReservationsBatch(ctx, 100, []int64{actA})
	if err != nil {
		t.Fatalf("ExpireReservationsBatch: %v", err)
	}
	if n != 1 {
		t.Errorf("expected 1 expired (B only), got %d", n)
	}

	var statusA, statusB string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", resA).Scan(&statusA)
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", resB).Scan(&statusB)
	if statusA != "active" {
		t.Errorf("excluded activity's reservation: expected still active, got %q", statusA)
	}
	if statusB != "expired" {
		t.Errorf("non-excluded activity's reservation: expected expired, got %q", statusB)
	}

	var counterA, counterB int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", actA).Scan(&counterA)
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", actB).Scan(&counterB)
	if counterA != 1 {
		t.Errorf("excluded activity counter: expected 1 (untouched), got %d", counterA)
	}
	if counterB != 0 {
		t.Errorf("expired activity counter: expected decremented to 0, got %d", counterB)
	}
}

// TestReconcileCounters_ConcurrentWithCreateReservation exercises the
// per-activity reconcile racing live reservation traffic on the same
// activity (-race). Capacity comfortably exceeds the create volume, so
// every create must succeed; afterwards a quiescent reconcile must
// converge the counter to the actual row count with zero failures.
func TestReconcileCounters_ConcurrentWithCreateReservation(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newRepo()

	activityID := insertActivity(t, 100)
	const creators = 20

	// Seed fixable drift so the racing reconcile has real work.
	if _, err := testDB.Exec(
		"UPDATE ticket_stock SET active_reservations = 7 WHERE activity_id = $1", activityID,
	); err != nil {
		t.Fatalf("seed drift: %v", err)
	}

	userIDs := make([]uuid.UUID, creators)
	for i := range userIDs {
		userIDs[i] = insertUser(t)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, creators+1)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			if _, _, err := repo.ReconcileCounters(ctx); err != nil {
				errCh <- fmt.Errorf("concurrent ReconcileCounters: %w", err)
				return
			}
		}
	}()
	for i := 0; i < creators; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := repo.CreateReservation(ctx, activityID, userIDs[i], 30*time.Second); err != nil {
				errCh <- fmt.Errorf("concurrent CreateReservation[%d]: %w", i, err)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	// Quiesced: one final reconcile must fully converge with no failures.
	if _, failed, err := repo.ReconcileCounters(ctx); err != nil {
		t.Fatalf("final ReconcileCounters: %v", err)
	} else if len(failed) != 0 {
		t.Fatalf("final ReconcileCounters reported failed activities: %v", failed)
	}

	var counter, actual int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&counter)
	testDB.QueryRow("SELECT COUNT(*) FROM reservations WHERE activity_id = $1 AND status = 'active'", activityID).Scan(&actual)
	if actual != creators {
		t.Errorf("expected %d actual active reservations, got %d", creators, actual)
	}
	if counter != actual {
		t.Errorf("counter (%d) did not converge to actual active rows (%d)", counter, actual)
	}
}

// ── CancelReservation ─────────────────────────────────────────────────────────

func TestCancelReservation_Basic(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if err := repo.CancelReservation(ctx, resID, userID); err != nil {
		t.Fatalf("CancelReservation: %v", err)
	}

	var status string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", resID).Scan(&status)
	if status != "cancelled" {
		t.Errorf("expected status='cancelled', got %q", status)
	}

	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 0 {
		t.Errorf("expected active_reservations=0, got %d", active)
	}
}

func TestCancelReservation_NotFound(t *testing.T) {
	truncateAll(t)
	repo := newRepo()
	ctx := context.Background()

	err := repo.CancelReservation(ctx, uuid.New(), uuid.New())
	if !errors.Is(err, appErr.ErrReservationNotFound) {
		t.Errorf("expected ErrReservationNotFound, got %v", err)
	}
}

func TestCancelReservation_WrongUser(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	owner := insertUser(t)
	other := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, owner, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	err = repo.CancelReservation(ctx, resID, other)
	if !errors.Is(err, appErr.ErrForbidden) {
		t.Errorf("expected ErrForbidden, got %v", err)
	}
}

func TestCancelReservation_AlreadyConfirmed(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, resID, userID); err != nil {
		t.Fatalf("ConfirmReservation: %v", err)
	}

	err = repo.CancelReservation(ctx, resID, userID)
	if !errors.Is(err, appErr.ErrReservationAlreadyConfirmed) {
		t.Errorf("expected ErrReservationAlreadyConfirmed, got %v", err)
	}
}

func TestCancelReservation_AlreadyExpired(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Create with negative TTL so expires_at is in the past.
	resID, err := repo.CreateReservation(ctx, activityID, userID, -1*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	// Run cleanup to transition the row to 'expired'.
	if _, err := repo.ExpireReservationsBatch(ctx, 100, nil); err != nil {
		t.Fatalf("ExpireReservationsBatch: %v", err)
	}

	err = repo.CancelReservation(ctx, resID, userID)
	if !errors.Is(err, appErr.ErrReservationExpired) {
		t.Errorf("expected ErrReservationExpired, got %v", err)
	}
}

func TestCancelReservation_AlreadyCancelled(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if err := repo.CancelReservation(ctx, resID, userID); err != nil {
		t.Fatalf("first CancelReservation: %v", err)
	}

	err = repo.CancelReservation(ctx, resID, userID)
	if !errors.Is(err, appErr.ErrReservationCancelled) {
		t.Errorf("expected ErrReservationCancelled, got %v", err)
	}
}

// ── Checkout ──────────────────────────────────────────────────────────────────

func TestCheckout_Basic(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	if _, err := testDB.Exec(`UPDATE activities SET price_cents = 150000, currency = 'TWD' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("set price: %v", err)
	}
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	result, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, nil)
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if result.OrderID == 0 {
		t.Error("expected non-zero OrderID")
	}
	if result.AmountCents != 150000 || result.Currency != "TWD" {
		t.Errorf("expected 150000/TWD, got %d/%q", result.AmountCents, result.Currency)
	}
	if result.Status != "pending_payment" {
		t.Errorf("expected status pending_payment, got %q", result.Status)
	}

	// Reservation must remain 'active' — checkout does not transition status.
	var status string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", reservationID).Scan(&status)
	if status != "active" {
		t.Errorf("expected reservation to remain active, got %q", status)
	}
}

func TestCheckout_Idempotent_SingleOrder(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	first, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, nil)
	if err != nil {
		t.Fatalf("first Checkout: %v", err)
	}
	second, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, nil)
	if err != nil {
		t.Fatalf("second Checkout: %v", err)
	}

	if first.OrderID != second.OrderID {
		t.Errorf("expected same OrderID across repeat calls, got %d and %d", first.OrderID, second.OrderID)
	}
	if first.AmountCents != second.AmountCents || first.Currency != second.Currency {
		t.Errorf("expected identical snapshot across repeat calls, got %+v and %+v", first, second)
	}

	var count int
	testDB.QueryRow("SELECT COUNT(*) FROM orders WHERE reservation_id = $1", reservationID).Scan(&count)
	if count != 1 {
		t.Errorf("expected exactly 1 order, got %d", count)
	}
}

func TestCheckout_ExtendsExpiresAt(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if _, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, nil); err != nil {
		t.Fatalf("first Checkout: %v", err)
	}
	var firstExpiry time.Time
	testDB.QueryRow("SELECT expires_at FROM reservations WHERE id = $1", reservationID).Scan(&firstExpiry)

	if _, err := repo.Checkout(ctx, reservationID, userID, 10*time.Minute, nil); err != nil {
		t.Fatalf("second Checkout: %v", err)
	}
	var secondExpiry time.Time
	testDB.QueryRow("SELECT expires_at FROM reservations WHERE id = $1", reservationID).Scan(&secondExpiry)

	if !secondExpiry.After(firstExpiry) {
		t.Errorf("expected expires_at to advance, got %v then %v", firstExpiry, secondExpiry)
	}
}

func TestCheckout_NotFound(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRepo()

	_, err := repo.Checkout(context.Background(), uuid.New(), userID, 5*time.Minute, nil)
	if !errors.Is(err, appErr.ErrReservationNotFound) {
		t.Errorf("expected ErrReservationNotFound, got %v", err)
	}
}

func TestCheckout_WrongUser(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	owner := insertUser(t)
	other := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, owner, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, other, 5*time.Minute, nil)
	if !errors.Is(err, appErr.ErrForbidden) {
		t.Errorf("expected ErrForbidden, got %v", err)
	}
}

func TestCheckout_BannedUser(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t) // starts active
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if _, err := testDB.Exec(`UPDATE users SET status = 'banned' WHERE id = $1`, userID); err != nil {
		t.Fatalf("ban user: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, nil)
	if !errors.Is(err, appErr.ErrUserBanned) {
		t.Errorf("expected ErrUserBanned, got %v", err)
	}
}

func TestCheckout_AlreadyConfirmed(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, resID, userID); err != nil {
		t.Fatalf("ConfirmReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, nil)
	if !errors.Is(err, appErr.ErrReservationAlreadyConfirmed) {
		t.Errorf("expected ErrReservationAlreadyConfirmed, got %v", err)
	}
}

func TestCheckout_Expired(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, -1*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, nil)
	if !errors.Is(err, appErr.ErrReservationExpired) {
		t.Errorf("expected ErrReservationExpired, got %v", err)
	}
}

func TestCheckout_Cancelled(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := repo.CancelReservation(ctx, resID, userID); err != nil {
		t.Fatalf("CancelReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, nil)
	if !errors.Is(err, appErr.ErrReservationCancelled) {
		t.Errorf("expected ErrReservationCancelled, got %v", err)
	}
}

// TestConcurrentCheckout_SameReservation verifies checkout's idempotency
// under real concurrency. Unlike TestConcurrentConfirm_SameReservation (where
// exactly one caller wins because confirm transitions status away from
// 'active'), checkout never transitions status — so every concurrent caller
// must succeed and observe the same order.
func TestConcurrentCheckout_SameReservation(t *testing.T) {
	truncateAll(t)

	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	const goroutines = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	var results []repository.CheckoutResult
	var errs []error

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, nil)
			mu.Lock()
			results = append(results, result)
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: expected success, got %v", i, err)
		}
	}

	firstOrderID := results[0].OrderID
	for i, r := range results {
		if r.OrderID != firstOrderID {
			t.Errorf("goroutine %d: expected OrderID %d, got %d", i, firstOrderID, r.OrderID)
		}
	}

	var count int
	testDB.QueryRow("SELECT COUNT(*) FROM orders WHERE reservation_id = $1", reservationID).Scan(&count)
	if count != 1 {
		t.Errorf("expected exactly 1 order, got %d", count)
	}
}

// TestCheckout_IdempotencyKey_Stored verifies the client-supplied key is
// stored, and survives a repeat checkout call untouched (same "first
// snapshot wins" principle already used for amount_cents/currency) — and,
// since *uuid.UUID as a nullable bind parameter is new territory for this
// repo (previously only used on the scan side), that passing nil doesn't
// panic and correctly stores SQL NULL.
func TestCheckout_IdempotencyKey_Stored(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// nil must not panic and must store SQL NULL.
	noKeyActivity := insertActivity(t, 10)
	noKeyRes, err := repo.CreateReservation(ctx, noKeyActivity, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if _, err := repo.Checkout(ctx, noKeyRes, userID, 5*time.Minute, nil); err != nil {
		t.Fatalf("Checkout with nil idempotencyKey: %v", err)
	}
	var nullKey sql.NullString
	testDB.QueryRow("SELECT idempotency_key FROM orders WHERE reservation_id = $1", noKeyRes).Scan(&nullKey)
	if nullKey.Valid {
		t.Errorf("expected NULL idempotency_key, got %q", nullKey.String)
	}

	// A real key is stored, and a repeat call doesn't overwrite it even if a
	// different key is (incorrectly) supplied the second time. A separate
	// activity avoids the one-active-reservation-per-activity guard.
	keyedActivity := insertActivity(t, 10)
	keyedRes, err := repo.CreateReservation(ctx, keyedActivity, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	key := uuid.New()
	if _, err := repo.Checkout(ctx, keyedRes, userID, 5*time.Minute, &key); err != nil {
		t.Fatalf("Checkout with idempotencyKey: %v", err)
	}
	otherKey := uuid.New()
	if _, err := repo.Checkout(ctx, keyedRes, userID, 5*time.Minute, &otherKey); err != nil {
		t.Fatalf("repeat Checkout: %v", err)
	}
	var storedKey uuid.UUID
	testDB.QueryRow("SELECT idempotency_key FROM orders WHERE reservation_id = $1", keyedRes).Scan(&storedKey)
	if storedKey != key {
		t.Errorf("expected first call's key %s to survive, got %s", key, storedKey)
	}
}

// TestCheckout_IdempotencyKeyConflict verifies that reusing a client-supplied
// key across two different reservations is rejected, not silently ignored or
// left to surface as a generic 500.
func TestCheckout_IdempotencyKeyConflict(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Separate activities: CreateReservation forbids a second active
	// reservation for the same user+activity, which would otherwise mask
	// the idempotency_key conflict this test targets.
	firstActivity := insertActivity(t, 10)
	firstRes, err := repo.CreateReservation(ctx, firstActivity, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation 1: %v", err)
	}
	secondActivity := insertActivity(t, 10)
	secondRes, err := repo.CreateReservation(ctx, secondActivity, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation 2: %v", err)
	}

	sharedKey := uuid.New()
	if _, err := repo.Checkout(ctx, firstRes, userID, 5*time.Minute, &sharedKey); err != nil {
		t.Fatalf("first Checkout: %v", err)
	}

	_, err = repo.Checkout(ctx, secondRes, userID, 5*time.Minute, &sharedKey)
	if !errors.Is(err, appErr.ErrIdempotencyKeyConflict) {
		t.Errorf("expected ErrIdempotencyKeyConflict, got %v", err)
	}
}
