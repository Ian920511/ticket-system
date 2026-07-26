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
func truncateAll(t testing.TB) {
	t.Helper()
	if _, err := testDB.Exec("TRUNCATE payments, orders, reservations, ticket_stock, user_activity_ticket_counts, ticket_tiers, activities, refresh_tokens, users RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("truncateAll: %v", err)
	}
}

// insertActivity inserts a test activity together with one tier and returns
// (activityID, tierID).
func insertActivity(t testing.TB, totalTickets int) (int64, int64) {
	t.Helper()
	var activityID int64
	err := testDB.QueryRow(
		`INSERT INTO activities (name) VALUES ($1) RETURNING id`,
		fmt.Sprintf("test-%d", time.Now().UnixNano()),
	).Scan(&activityID)
	if err != nil {
		t.Fatalf("insertActivity: %v", err)
	}
	tierID := insertTier(t, activityID, totalTickets)
	return activityID, tierID
}

// insertTier adds an additional tier (with its own independent stock pool)
// to an existing activity and returns the new tier's ID.
func insertTier(t testing.TB, activityID int64, totalTickets int) int64 {
	t.Helper()
	var tierID int64
	err := testDB.QueryRow(
		// Non-zero by default: money paths compared against a zero amount pass
		// trivially, so a free fixture ticket would let an amount defect through
		// unnoticed. Tests needing a specific figure override it (setPriceCents).
		`INSERT INTO ticket_tiers (activity_id, name, price_cents, currency) VALUES ($1, $2, 150000, 'TWD') RETURNING id`,
		activityID, fmt.Sprintf("tier-%d", time.Now().UnixNano()),
	).Scan(&tierID)
	if err != nil {
		t.Fatalf("insertTier: %v", err)
	}
	if _, err := testDB.Exec(
		`INSERT INTO ticket_stock (activity_id, tier_id, total_quantity) VALUES ($1, $2, $3)`,
		activityID, tierID, totalTickets,
	); err != nil {
		t.Fatalf("insertTier ticket_stock: %v", err)
	}
	return tierID
}

// insertUser creates a test user and returns its UUID.
func insertUser(t testing.TB) uuid.UUID {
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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	id, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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
	activityID, activityIDTier := insertActivity(t, 1)
	user1 := insertUser(t)
	user2 := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	_, err := repo.CreateReservation(ctx, activityID, activityIDTier, user1, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("first reservation failed: %v", err)
	}

	_, err = repo.CreateReservation(ctx, activityID, activityIDTier, user2, 30*time.Second, 1)
	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Fatalf("expected ErrSoldOut, got %v", err)
	}
}

func TestCreateReservation_AlreadyPurchased(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Create and confirm a reservation for this user
	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("first reservation: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, resID, userID); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	// Second reservation for same user+activity must fail
	_, err = repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if !errors.Is(err, appErr.ErrAlreadyPurchased) {
		t.Errorf("expected ErrAlreadyPurchased, got %v", err)
	}
}

func TestCreateReservation_DuplicateActiveReservation(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// First reservation (still active, not confirmed)
	_, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("first reservation: %v", err)
	}

	// Second reservation for same user+activity must fail even without confirming
	_, err = repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if !errors.Is(err, appErr.ErrAlreadyPurchased) {
		t.Errorf("expected ErrAlreadyPurchased for duplicate active reservation, got %v", err)
	}
}

// TestConcurrentCreateReservation_SameUserSameTier_AtMostOneActive is the
// concurrent counterpart of TestCreateReservation_DuplicateActiveReservation
// above, which only covers the sequential case.
//
// "One active reservation per user per tier" is checked by a SELECT EXISTS in
// CreateReservation and then acted on by a separate INSERT. Under concurrency
// every caller's EXISTS can observe the pre-insert state and pass, so the rule
// has to be backed by a database constraint — the project's own standing rule
// (CLAUDE.md: idempotency "using database constraints, not application
// memory"). The UNIQUE partial index on reservations covered only
// status='confirmed'; nothing covered status='active'.
//
// In production the Redis queue's per-user SETNX serialises one caller's
// in-flight requests and hides this, but that is an application-layer guard on
// a different datastore: it disappears the moment anything reaches the
// repository without going through the queue. Repository tests do exactly
// that, which is why this gap is visible here and nowhere else.
func TestConcurrentCreateReservation_SameUserSameTier_AtMostOneActive(t *testing.T) {
	truncateAll(t)

	const racers = 4
	// Stock deliberately exceeds the racer count: the point is the per-user
	// rule, not the stock guard. If stock were the limit, it would mask the
	// defect by rejecting the extra callers for the wrong reason.
	activityID, tierID := insertActivity(t, racers*2)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Deterministic, not timing-luck. CreateReservation runs its EXISTS guard
	// (statement 2) before it touches ticket_stock (statement 5), so holding
	// the stock row's lock externally parks every caller *after* it has passed
	// the guard and *before* any of them can commit — which is exactly the
	// interleaving the guard fails to survive. Racing the callers without this
	// blocker leaves the window open for well under a millisecond and the
	// defect hides.
	blocker, err := testDB.Begin()
	if err != nil {
		t.Fatalf("begin blocker tx: %v", err)
	}
	var locked int
	if err := blocker.QueryRow(
		`SELECT active_reservations FROM ticket_stock WHERE activity_id = $1 AND tier_id = $2 FOR UPDATE`,
		activityID, tierID,
	).Scan(&locked); err != nil {
		t.Fatalf("blocker lock: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = repo.CreateReservation(ctx, activityID, tierID, userID, 30*time.Second, 1)
		}(i)
	}

	// Let every caller clear its EXISTS guard and pile up on the stock row.
	time.Sleep(300 * time.Millisecond)
	if err := blocker.Rollback(); err != nil {
		t.Fatalf("blocker rollback: %v", err)
	}
	wg.Wait()

	created, rejected := 0, 0
	var unexpected []error
	for _, err := range errs {
		switch {
		case err == nil:
			created++
		case errors.Is(err, appErr.ErrAlreadyPurchased):
			rejected++
		default:
			unexpected = append(unexpected, err)
		}
	}

	var activeRows int
	if err := testDB.QueryRow(
		`SELECT COUNT(*) FROM reservations WHERE user_id = $1 AND tier_id = $2 AND status = 'active'`,
		userID, tierID,
	).Scan(&activeRows); err != nil {
		t.Fatalf("count active reservations: %v", err)
	}

	// Assertion 1 — the rule itself, counted from rows.
	if activeRows > 1 {
		t.Errorf(`DUPLICATE ACTIVE RESERVATIONS: user holds %d active reservations on tier %d,
but the rule is one per user per tier. %d of %d concurrent callers were admitted.
The SELECT EXISTS guard is check-then-act: every caller observed the pre-insert
state and passed, and no database constraint covers status='active'.`,
			activeRows, tierID, created, racers)
	}

	// Assertion 2 — rejections must be the business error, never a raw driver
	// error. A bare unique-violation surfacing here would reach the client as
	// a 500 instead of the 409 this condition already has a mapping for.
	if len(unexpected) > 0 {
		t.Errorf("expected only ErrAlreadyPurchased rejections, got %d other error(s): %v",
			len(unexpected), unexpected)
	}

	// Assertion 3 — losing callers must not leak stock. Each caller increments
	// active_reservations before inserting, so a rejected insert has to roll
	// that back with it or the counter drifts above reality (false sold-out).
	counter := readStockCounter(t, activityID, tierID)
	real := readRealActive(t, tierID)
	if counter != real {
		t.Errorf("stock counter drifted after rejected concurrent inserts: counter=%d, real active=%d",
			counter, real)
	}
}

func TestCreateReservation_BannedUser(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t) // starts active
	repo := newRepo()
	ctx := context.Background()

	// Simulate admin banning the user before CreateReservation.
	if _, err := testDB.Exec(`UPDATE users SET status = 'banned' WHERE id = $1`, userID); err != nil {
		t.Fatalf("ban user: %v", err)
	}

	_, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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

// TestCreateReservation_QuantityGreaterThanOne verifies a single reservation
// can atomically claim N>1 tickets in one step, and that N is stored on the
// reservation row itself.
func TestCreateReservation_QuantityGreaterThanOne(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	id, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 3)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var active, quantity int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 3 {
		t.Errorf("expected active_reservations=3, got %d", active)
	}
	testDB.QueryRow("SELECT quantity FROM reservations WHERE id = $1", id).Scan(&quantity)
	if quantity != 3 {
		t.Errorf("expected reservations.quantity=3, got %d", quantity)
	}
}

// TestCreateReservation_QuantityExceedsRemainingStock_CleanSoldOut verifies
// that requesting more tickets than remain — even though some stock is left
// — fails cleanly with ErrSoldOut and allocates nothing, rather than
// partially fulfilling the request.
func TestCreateReservation_QuantityExceedsRemainingStock_CleanSoldOut(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 5)
	existingUser := insertUser(t)
	newUser := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, existingUser, 30*time.Second, 5); err != nil {
		t.Fatalf("seed reservation: %v", err)
	}

	// Cancel isn't involved: 5 total, 5 already active leaves 0 remaining, but
	// exercise the "some stock left, still not enough" shape explicitly by
	// releasing 2 back first.
	if _, err := testDB.Exec("UPDATE ticket_stock SET active_reservations = 2 WHERE activity_id = $1", activityID); err != nil {
		t.Fatalf("simulate partial availability: %v", err)
	}

	_, err := repo.CreateReservation(ctx, activityID, activityIDTier, newUser, 30*time.Second, 4)
	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Fatalf("expected ErrSoldOut when requesting 4 against 3 remaining, got %v", err)
	}

	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 2 {
		t.Errorf("rejected request must not allocate anything: expected active_reservations=2 (untouched), got %d", active)
	}
	var newUserReservations int
	testDB.QueryRow("SELECT COUNT(*) FROM reservations WHERE user_id = $1", newUser).Scan(&newUserReservations)
	if newUserReservations != 0 {
		t.Errorf("expected no reservation row created for the rejected request, got %d", newUserReservations)
	}
}

// ── ConfirmReservation ────────────────────────────────────────────────────────

func TestConfirmReservation_Basic(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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
// afterward, even if the tier's price is edited later (R-09).
func TestConfirmReservation_SnapshotsAmountAtConfirmTime(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	if _, err := testDB.Exec(`UPDATE ticket_tiers SET price_cents = 150000, currency = 'TWD' WHERE id = $1`, activityIDTier); err != nil {
		t.Fatalf("set price: %v", err)
	}
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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

	// Change the tier's price AFTER the order exists.
	if _, err := testDB.Exec(`UPDATE ticket_tiers SET price_cents = 999999 WHERE id = $1`, activityIDTier); err != nil {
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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, -1*time.Second, 1)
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
	activityID, activityIDTier := insertActivity(t, 10)
	owner := insertUser(t)
	other := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, owner, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	err = repo.ConfirmReservation(ctx, resID, other)
	if !errors.Is(err, appErr.ErrForbidden) {
		t.Errorf("expected ErrForbidden (ownership mismatch), got %v", err)
	}
}

// TestConfirmReservation_AlreadyConfirmed: second confirm must fail with the
// state-specific error (not the generic expired one), mirroring Cancel/Checkout.
func TestConfirmReservation_AlreadyConfirmed(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, _ := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)

	if err := repo.ConfirmReservation(ctx, reservationID, userID); err != nil {
		t.Fatalf("first confirm: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, reservationID, userID); !errors.Is(err, appErr.ErrReservationAlreadyConfirmed) {
		t.Fatalf("expected ErrReservationAlreadyConfirmed on second confirm, got %v", err)
	}
}

// TestConfirmReservation_Cancelled: confirming a cancelled reservation must
// fail with the state-specific error, not the generic expired one.
func TestConfirmReservation_Cancelled(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := repo.CancelReservation(ctx, reservationID, userID); err != nil {
		t.Fatalf("CancelReservation: %v", err)
	}

	if err := repo.ConfirmReservation(ctx, reservationID, userID); !errors.Is(err, appErr.ErrReservationCancelled) {
		t.Fatalf("expected ErrReservationCancelled, got %v", err)
	}
}

func TestConfirmReservation_BannedUser(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t) // starts active
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, _ := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	repo.ConfirmReservation(ctx, reservationID, userID)

	var amountBefore int64
	testDB.QueryRow("SELECT amount_cents FROM orders WHERE reservation_id = $1", reservationID).Scan(&amountBefore)

	// A second INSERT with the same reservation_id must be silently ignored.
	_, err := testDB.Exec(`
		INSERT INTO orders (reservation_id, activity_id, tier_id, user_id, status, amount_cents, currency)
		VALUES ($1, $2, $3, $4, 'created', 999999, 'USD')
		ON CONFLICT (reservation_id) DO NOTHING
	`, reservationID, activityID, activityIDTier, userID)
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

// TestConfirmReservation_QuantityGreaterThanOne_AmountMultiplied verifies
// that confirming a quantity=N reservation moves exactly N units of stock
// (not 1) and snapshots the order's amount_cents as unit price * N.
func TestConfirmReservation_QuantityGreaterThanOne_AmountMultiplied(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	if _, err := testDB.Exec(`UPDATE ticket_tiers SET price_cents = 1000, currency = 'TWD' WHERE id = $1`, activityIDTier); err != nil {
		t.Fatalf("set price: %v", err)
	}
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 3)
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
	if confirmed != 3 {
		t.Errorf("expected confirmed_quantity=3, got %d", confirmed)
	}
	if active != 0 {
		t.Errorf("expected active_reservations=0, got %d", active)
	}

	var amountCents, orderQuantity int64
	testDB.QueryRow(
		"SELECT amount_cents, quantity FROM orders WHERE reservation_id = $1", reservationID,
	).Scan(&amountCents, &orderQuantity)
	if amountCents != 3000 {
		t.Errorf("expected amount_cents=3000 (1000*3), got %d", amountCents)
	}
	if orderQuantity != 3 {
		t.Errorf("expected orders.quantity=3, got %d", orderQuantity)
	}
}

// ── ExpireReservationsBatch ───────────────────────────────────────────────────

func TestExpireReservationsBatch_Basic(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	repo := newRepo()
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		u := insertUser(t)
		if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, u, -1*time.Second, 1); err != nil {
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
	activityID, activityIDTier := insertActivity(t, 10)
	u1, u2, u3 := insertUser(t), insertUser(t), insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Confirm 1 ticket (normal TTL).
	validID, _ := repo.CreateReservation(ctx, activityID, activityIDTier, u1, 30*time.Second, 1)
	repo.ConfirmReservation(ctx, validID, u1)

	// Add 2 expired active reservations.
	repo.CreateReservation(ctx, activityID, activityIDTier, u2, -1*time.Second, 1)
	repo.CreateReservation(ctx, activityID, activityIDTier, u3, -1*time.Second, 1)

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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Active reservation with a valid TTL – must NOT be expired.
	repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)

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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	checkout, err := repo.Checkout(ctx, resID, userID, 5*time.Minute, time.Hour, nil)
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

// TestExpireReservationsBatch_SumsQuantityAcrossMixedReservations verifies
// the batch expiry aggregation sums ticket quantities (SUM) rather than
// counting reservation rows (COUNT), when the expiring reservations carry
// different quantities.
func TestExpireReservationsBatch_SumsQuantityAcrossMixedReservations(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 20)
	repo := newRepo()
	ctx := context.Background()

	quantities := []int64{2, 3, 5}
	for _, q := range quantities {
		u := insertUser(t)
		if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, u, -1*time.Second, q); err != nil {
			t.Fatalf("CreateReservation(quantity=%d): %v", q, err)
		}
	}

	n, err := repo.ExpireReservationsBatch(ctx, 100, nil)
	if err != nil {
		t.Fatalf("ExpireReservationsBatch: %v", err)
	}
	if n != 10 {
		t.Errorf("expected 10 tickets expired (2+3+5), got %d", n)
	}

	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 0 {
		t.Errorf("expected active_reservations=0 after expiring all 10 tickets, got %d", active)
	}
}

// ── Concurrency / Oversell Protection ────────────────────────────────────────

// TestConcurrentCreateReservation_NoOverselling is the primary correctness test.
// 100 goroutines (each with a unique user) compete for 10 tickets.
func TestConcurrentCreateReservation_NoOverselling(t *testing.T) {
	truncateAll(t)

	const totalTickets = 10
	const goroutines = 100

	activityID, activityIDTier := insertActivity(t, totalTickets)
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
			_, err := repo.CreateReservation(ctx, activityID, activityIDTier, uid, 30*time.Second, 1)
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

// TestConcurrentCreateReservation_VaryingQuantities_NoOverselling extends
// TestConcurrentCreateReservation_NoOverselling to prove the SUM-based
// oversell guard holds when concurrent callers request *different* quantities
// (not just uniformly 1 ticket each) — the scenario a naive per-row check
// could miss.
func TestConcurrentCreateReservation_VaryingQuantities_NoOverselling(t *testing.T) {
	truncateAll(t)

	const totalTickets = 20
	const goroutines = 30

	activityID, activityIDTier := insertActivity(t, totalTickets)
	repo := newRepo()
	ctx := context.Background()

	users := make([]uuid.UUID, goroutines)
	quantities := make([]int64, goroutines)
	for i := range users {
		users[i] = insertUser(t)
		quantities[i] = int64(1 + i%3) // mix of 1, 2, 3 tickets per attempt
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var successCount int
	var successTickets int64

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(uid uuid.UUID, qty int64) {
			defer wg.Done()
			_, err := repo.CreateReservation(ctx, activityID, activityIDTier, uid, 30*time.Second, qty)
			if err == nil {
				mu.Lock()
				successCount++
				successTickets += qty
				mu.Unlock()
			} else if !errors.Is(err, appErr.ErrSoldOut) {
				t.Errorf("unexpected error for qty=%d: %v", qty, err)
			}
		}(users[i], quantities[i])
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
	if int64(active) != successTickets {
		t.Errorf("active_reservations (%d) must equal the sum of successful requests' quantities (%d)", active, successTickets)
	}
	if successTickets > totalTickets {
		t.Errorf("more tickets granted (%d) than total available (%d)", successTickets, totalTickets)
	}
	t.Logf("goroutines=%d tickets=%d succeeded=%d successTickets=%d active=%d", goroutines, total, successCount, successTickets, active)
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

	activityID, activityIDTier := insertActivity(t, 2) // total_quantity=2
	existingUser := insertUser(t)
	blockerUser := insertUser(t)
	victimUser := insertUser(t)

	// Pre-existing active reservation leaves exactly 1 slot.
	if _, err := testDB.Exec(
		`INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at)
		 VALUES ($1, $2, $3, $4, 'active', now() + interval '5 minutes')`,
		uuid.New(), activityID, activityIDTier, existingUser,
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
		WHERE activity_id = $1 AND tier_id = $2
		  AND (total_quantity - confirmed_quantity - active_reservations) > 0
		RETURNING active_reservations
	`, activityID, activityIDTier).Scan(&newActive)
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
			`INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at)
			 VALUES ($1, $2, $3, $4, 'active', now() + interval '5 minutes')`,
			uuid.New(), activityID, activityIDTier, blockerUser,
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
	_, err = repo.CreateReservation(ctx, activityID, activityIDTier, victimUser, 30*time.Second, 1)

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

	activityID, activityIDTier := insertActivity(t, totalTickets)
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
			_, err := repo.CreateReservation(ctx, activityID, activityIDTier, uid, 30*time.Second, 1)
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

	activityID, activityIDTier := insertActivity(t, totalTickets)
	repo := newRepo()
	ctx := context.Background()

	type resEntry struct {
		id     uuid.UUID
		userID uuid.UUID
	}
	entries := make([]resEntry, totalTickets)
	for i := 0; i < totalTickets; i++ {
		uid := insertUser(t)
		id, err := repo.CreateReservation(ctx, activityID, activityIDTier, uid, 30*time.Second, 1)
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

	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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

	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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

	activityID, activityIDTier := insertActivity(t, 1) // one real ticket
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

	_, err := repo.CreateReservation(ctx, activityID, activityIDTier, newUser, 30*time.Second, 1)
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

// ── Purchase Limit (cross-tier) ───────────────────────────────────────────────

// setMaxTicketsPerUser configures the per-user purchase limit directly via
// SQL — these tests exercise CreateReservation's enforcement, not the admin
// update path that normally sets this field.
func setMaxTicketsPerUser(t *testing.T, activityID int64, max int) {
	t.Helper()
	if _, err := testDB.Exec("UPDATE activities SET max_tickets_per_user = $1 WHERE id = $2", max, activityID); err != nil {
		t.Fatalf("setMaxTicketsPerUser: %v", err)
	}
}

func reservedQuantity(t *testing.T, userID uuid.UUID, activityID int64) int64 {
	t.Helper()
	var reserved int64
	err := testDB.QueryRow(
		"SELECT COALESCE(reserved_quantity, 0) FROM user_activity_ticket_counts WHERE user_id = $1 AND activity_id = $2",
		userID, activityID,
	).Scan(&reserved)
	if err != nil && err != sql.ErrNoRows {
		t.Fatalf("reservedQuantity: %v", err)
	}
	return reserved
}

// TestCreateReservation_PurchaseLimit_SingleRequestExceedsMax verifies the
// constant pre-check: a single request whose own quantity already exceeds
// the limit is rejected immediately, without ever touching ticket_stock or
// creating a user_activity_ticket_counts row.
func TestCreateReservation_PurchaseLimit_SingleRequestExceedsMax(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, tierID := insertActivity(t, 100)
	setMaxTicketsPerUser(t, activityID, 4)
	userID := insertUser(t)
	repo := newRepo()

	_, err := repo.CreateReservation(ctx, activityID, tierID, userID, 30*time.Second, 6)
	if !errors.Is(err, appErr.ErrPurchaseLimitExceeded) {
		t.Errorf("expected ErrPurchaseLimitExceeded, got %v", err)
	}

	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE tier_id = $1", tierID).Scan(&active)
	if active != 0 {
		t.Errorf("expected active_reservations untouched at 0, got %d", active)
	}
	if reserved := reservedQuantity(t, userID, activityID); reserved != 0 {
		t.Errorf("expected no user_activity_ticket_counts row for a rejected first request, got reserved_quantity=%d", reserved)
	}
}

// TestCreateReservation_PurchaseLimit_ExactBoundarySucceeds is the
// off-by-one guard: quantity exactly equal to the limit must succeed, not
// be rejected as if it were "at or above."
func TestCreateReservation_PurchaseLimit_ExactBoundarySucceeds(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, tierID := insertActivity(t, 100)
	setMaxTicketsPerUser(t, activityID, 4)
	userID := insertUser(t)
	repo := newRepo()

	if _, err := repo.CreateReservation(ctx, activityID, tierID, userID, 30*time.Second, 4); err != nil {
		t.Fatalf("CreateReservation at exact limit: %v", err)
	}
	if reserved := reservedQuantity(t, userID, activityID); reserved != 4 {
		t.Errorf("expected reserved_quantity=4, got %d", reserved)
	}
}

// TestCreateReservation_PurchaseLimit_CumulativeAcrossTiers_Concurrent is the
// core regression for the user's cross-tier requirement: the limit must be
// enforced as a SUM across all of a user's tiers for the activity, not
// checked independently per tier. Two concurrent requests against two
// different tiers (2+2=4=limit) must both succeed and converge the shared
// counter to exactly 4 — not 2 racing reads that each wrongly believe
// "2+2 <= 4" independently and overshoot. A subsequent request on a third,
// untouched tier must then be rejected.
func TestCreateReservation_PurchaseLimit_CumulativeAcrossTiers_Concurrent(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, tierA := insertActivity(t, 100)
	tierB := insertTier(t, activityID, 100)
	tierC := insertTier(t, activityID, 100)
	setMaxTicketsPerUser(t, activityID, 4)
	userID := insertUser(t)
	repo := newRepo()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = repo.CreateReservation(ctx, activityID, tierA, userID, 30*time.Second, 2)
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = repo.CreateReservation(ctx, activityID, tierB, userID, 30*time.Second, 2)
	}()
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent request[%d]: expected success (2+2=4=limit), got %v", i, err)
		}
	}

	if reserved := reservedQuantity(t, userID, activityID); reserved != 4 {
		t.Errorf("expected cumulative reserved_quantity to converge to exactly 4, got %d", reserved)
	}

	// A third, untouched tier: proves the limit is enforced cumulatively
	// across tiers, not independently per tier (alreadyPurchased would
	// otherwise confound this check if it reused tierA or tierB).
	_, err := repo.CreateReservation(ctx, activityID, tierC, userID, 30*time.Second, 1)
	if !errors.Is(err, appErr.ErrPurchaseLimitExceeded) {
		t.Errorf("expected ErrPurchaseLimitExceeded for the 5th ticket on a new tier, got %v", err)
	}
}

// TestCancelReservation_PurchaseLimit_ReleasesQuota verifies cancelling
// releases the per-user counter, and the freed quota is immediately usable.
func TestCancelReservation_PurchaseLimit_ReleasesQuota(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, tierA := insertActivity(t, 100)
	tierB := insertTier(t, activityID, 100)
	setMaxTicketsPerUser(t, activityID, 4)
	userID := insertUser(t)
	repo := newRepo()

	resID, err := repo.CreateReservation(ctx, activityID, tierA, userID, 30*time.Second, 4)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if _, err := repo.CreateReservation(ctx, activityID, tierB, userID, 30*time.Second, 1); !errors.Is(err, appErr.ErrPurchaseLimitExceeded) {
		t.Fatalf("expected ErrPurchaseLimitExceeded before cancel, got %v", err)
	}

	if err := repo.CancelReservation(ctx, resID, userID); err != nil {
		t.Fatalf("CancelReservation: %v", err)
	}
	if reserved := reservedQuantity(t, userID, activityID); reserved != 0 {
		t.Errorf("expected reserved_quantity released to 0 after cancel, got %d", reserved)
	}

	if _, err := repo.CreateReservation(ctx, activityID, tierB, userID, 30*time.Second, 1); err != nil {
		t.Errorf("expected CreateReservation to succeed after cancel released quota, got %v", err)
	}
}

// TestExpireReservationsBatch_PurchaseLimit_ReleasesQuota verifies the batch
// expiry path releases the per-user counter too, not just ticket_stock.
func TestExpireReservationsBatch_PurchaseLimit_ReleasesQuota(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, tierID := insertActivity(t, 100)
	setMaxTicketsPerUser(t, activityID, 4)
	userID := insertUser(t)
	repo := newRepo()

	if _, err := repo.CreateReservation(ctx, activityID, tierID, userID, -1*time.Second, 4); err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	expired, err := repo.ExpireReservationsBatch(ctx, 100, nil)
	if err != nil {
		t.Fatalf("ExpireReservationsBatch: %v", err)
	}
	if expired != 4 {
		t.Fatalf("expected 4 expired (quantity), got %d", expired)
	}
	if reserved := reservedQuantity(t, userID, activityID); reserved != 0 {
		t.Errorf("expected reserved_quantity released to 0 after expiry, got %d", reserved)
	}
}

// TestCreateReservation_NoMaxTicketsPerUser_NoCounterRowWritten verifies the
// design's "only write when a limit is configured" rule: an activity with no
// max_tickets_per_user must never gain a user_activity_ticket_counts row.
func TestCreateReservation_NoMaxTicketsPerUser_NoCounterRowWritten(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, tierID := insertActivity(t, 100)
	userID := insertUser(t)
	repo := newRepo()

	if _, err := repo.CreateReservation(ctx, activityID, tierID, userID, 30*time.Second, 5); err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	var rows int
	testDB.QueryRow(
		"SELECT COUNT(*) FROM user_activity_ticket_counts WHERE user_id = $1 AND activity_id = $2",
		userID, activityID,
	).Scan(&rows)
	if rows != 0 {
		t.Errorf("expected no user_activity_ticket_counts row for an activity with no configured limit, got %d", rows)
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
	activityID, _ := insertActivity(t, 100)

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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()

	// Create a real active reservation so counter is correctly 1.
	if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1); err != nil {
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

// TestReconcileCounters_QuantityGreaterThanOne_FixesDrift verifies the
// reconcile SQL sums reservation quantities (SUM) rather than counting rows
// (COUNT) when converging a drifted counter.
func TestReconcileCounters_QuantityGreaterThanOne_FixesDrift(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, activityIDTier := insertActivity(t, 100)
	userID := insertUser(t)
	repo := newRepo()

	// One real active reservation for 5 tickets.
	if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 5); err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	// Drift the counter away from the true sum.
	if _, err := testDB.Exec(
		"UPDATE ticket_stock SET active_reservations = 99 WHERE activity_id = $1", activityID,
	); err != nil {
		t.Fatalf("simulate drift: %v", err)
	}

	n, failed, err := repo.ReconcileCounters(ctx)
	if err != nil {
		t.Fatalf("ReconcileCounters: %v", err)
	}
	if n != 1 {
		t.Errorf("expected 1 activity corrected, got %d", n)
	}
	if len(failed) != 0 {
		t.Errorf("expected no failed activities, got %v", failed)
	}

	var counter int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&counter)
	if counter != 5 {
		t.Errorf("expected counter converged to SUM(quantity)=5, got %d (COUNT(*) would have wrongly converged to 1)", counter)
	}
}

// TestReconcileCounters_ZeroActiveReservations_COALESCE is the regression
// test for the SUM(quantity) vs COUNT(*) COALESCE trap: when an activity has
// zero true active reservations but a stale nonzero counter, SUM over the
// empty group is SQL NULL (unlike COUNT, which is 0) — without COALESCE the
// drift would silently never be detected or corrected.
func TestReconcileCounters_ZeroActiveReservations_COALESCE(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, _ := insertActivity(t, 10)

	// No reservations at all for this activity, but the counter is stale.
	if _, err := testDB.Exec(
		"UPDATE ticket_stock SET active_reservations = 3 WHERE activity_id = $1", activityID,
	); err != nil {
		t.Fatalf("simulate drift: %v", err)
	}

	n, failed, err := newRepo().ReconcileCounters(ctx)
	if err != nil {
		t.Fatalf("ReconcileCounters: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 activity corrected (would be 0 without COALESCE), got %d", n)
	}
	if len(failed) != 0 {
		t.Errorf("expected no failed activities, got %v", failed)
	}

	var counter int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&counter)
	if counter != 0 {
		t.Errorf("expected counter corrected to 0, got %d", counter)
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

	poisoned, poisonedTier := insertActivity(t, 1) // total_quantity = 1
	healthy, _ := insertActivity(t, 100)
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
		`INSERT INTO reservations (id, activity_id, tier_id, status, expires_at, user_id)
		 VALUES ($1, $2, $3, 'active', now() - interval '1 minute', $4)`,
		uuid.New(), poisoned, poisonedTier, userID,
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
	if len(failed) != 1 || failed[0] != poisonedTier {
		t.Errorf("expected failed=[%d], got %v", poisonedTier, failed)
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

	actA, actATier := insertActivity(t, 10)
	actB, actBTier := insertActivity(t, 10)

	// One pre-expired reservation on each activity (negative TTL idiom).
	resA, err := repo.CreateReservation(ctx, actA, actATier, insertUser(t), -1*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation A: %v", err)
	}
	resB, err := repo.CreateReservation(ctx, actB, actBTier, insertUser(t), -1*time.Second, 1)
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

	activityID, activityIDTier := insertActivity(t, 100)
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
			if _, err := repo.CreateReservation(ctx, activityID, activityIDTier, userIDs[i], 30*time.Second, 1); err != nil {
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

// readStockCounter returns ticket_stock.active_reservations for one tier.
func readStockCounter(t testing.TB, activityID, tierID int64) int {
	t.Helper()
	var n int
	if err := testDB.QueryRow(
		`SELECT active_reservations FROM ticket_stock WHERE activity_id = $1 AND tier_id = $2`,
		activityID, tierID,
	).Scan(&n); err != nil {
		t.Fatalf("read active_reservations: %v", err)
	}
	return n
}

// readRealActive returns the true number of ticket units held by 'active'
// reservation rows for one tier — the ground truth active_reservations is
// supposed to mirror. Deliberately reads rows, not the counter.
func readRealActive(t testing.TB, tierID int64) int {
	t.Helper()
	var n int
	if err := testDB.QueryRow(
		`SELECT COALESCE(SUM(quantity), 0) FROM reservations WHERE tier_id = $1 AND status = 'active'`,
		tierID,
	).Scan(&n); err != nil {
		t.Fatalf("read real active reservations: %v", err)
	}
	return n
}

// TestReconcileCounters_ConcurrentBlockedUpdate_NoStaleRowCount is the
// self-healing path's counterpart to TestCreateReservation_ConcurrentBlocked
// Update_NoStaleAvailabilityCheck. ReconcileCounters' repair statement is an
// UPDATE on ticket_stock whose new value comes from a subquery over a
// *different* table (reservations). PostgreSQL's READ COMMITTED rule for an
// UPDATE that had to wait on a concurrent writer's row lock is explicit about
// what that costs:
//
//	"it can see the effects of concurrent updating commands on the same rows
//	 it is trying to update, but it does not see effects of those commands on
//	 other rows in the database."
//
// ticket_stock is "the same rows" — the concurrent create's increment IS
// re-read. reservations is "other rows" — the concurrent create's new
// reservation row is NOT. So the repair writes back a SUM taken before the
// create committed, pushing the counter *below* reality, which inflates
// availability and lets the tier oversell. Same defect class as Decision 27;
// that fix corrected CreateReservation but not this statement.
//
// The assertions below count real reservation rows instead of reading
// ticket_stock, on purpose: every other OVERSELL assertion in this file is
// counter-based (active+confirmed > total), and this bug corrupts the counter
// itself, so a counter-based check reads perfectly clean while tickets are
// being oversold. chk_ts_active_plus_confirmed_le_total is blind for the same
// reason — it only bounds the counter from above.
func TestReconcileCounters_ConcurrentBlockedUpdate_NoStaleRowCount(t *testing.T) {
	truncateAll(t)

	activityID, tierID := insertActivity(t, 2) // total_quantity=2
	blockerUser := insertUser(t)
	victimA := insertUser(t)
	victimB := insertUser(t)

	// Seed fixable drift: the counter claims 1 active reservation while no
	// reservation row exists. This is the precondition production is actually
	// in when ReconcileCounters runs — CleanupService only calls it after
	// ExpireReservationsBatch returned ErrActiveReservationsDrift.
	if _, err := testDB.Exec(
		`UPDATE ticket_stock SET active_reservations = 1 WHERE activity_id = $1 AND tier_id = $2`,
		activityID, tierID,
	); err != nil {
		t.Fatalf("seed drift: %v", err)
	}

	// Blocker: CreateReservation's exact conditional UPDATE, run directly so
	// the test controls when it commits. Executed synchronously, so the row
	// lock is held before ReconcileCounters is called below — the blocking is
	// guaranteed, not dependent on goroutine scheduling.
	tx, err := testDB.Begin()
	if err != nil {
		t.Fatalf("begin blocker tx: %v", err)
	}
	var blockerActive int
	err = tx.QueryRow(`
		UPDATE ticket_stock
		SET active_reservations = active_reservations + 1
		WHERE activity_id = $1 AND tier_id = $2
		  AND (total_quantity - confirmed_quantity - active_reservations) >= 1
		RETURNING active_reservations
	`, activityID, tierID).Scan(&blockerActive)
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
			`INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at, quantity)
			 VALUES ($1, $2, $3, $4, 'active', now() + interval '5 minutes', 1)`,
			uuid.New(), activityID, tierID, blockerUser,
		); err != nil {
			t.Errorf("blocker insert: %v", err)
			return
		}
		if err := tx.Commit(); err != nil {
			t.Errorf("blocker commit: %v", err)
		}
	}()

	// The row lock was taken synchronously above; this just lets the
	// background goroutine reach its pg_sleep.
	time.Sleep(100 * time.Millisecond)

	repo := newRepo()
	ctx := context.Background()

	// Victim: the real self-healing call. Its detection SELECT is not blocked
	// by the row lock and sees committed state (counter=1, real=0) → drift
	// detected → tier picked. Its repair UPDATE then blocks on the row lock.
	_, failed, err := repo.ReconcileCounters(ctx)

	<-blockerDone

	// No error and nothing quarantined either way: under contention the
	// repair declines silently, and with the old cross-table shape it wrote
	// the stale value just as silently. Neither path signals anything, which
	// is why the assertions below have to inspect state directly.
	if err != nil {
		t.Fatalf("ReconcileCounters: %v", err)
	}
	if len(failed) != 0 {
		t.Fatalf("ReconcileCounters reported failed tiers: %v", failed)
	}

	counterAfterReconcile := readStockCounter(t, activityID, tierID)
	realAfterReconcile := readRealActive(t, tierID)

	// Assertion 1 — direction, not equality. Under contention the correct
	// behaviour is to decline (leaving the counter temporarily high), not to
	// force convergence, so counter == real is NOT required here. What is
	// required is that the counter is never pushed *below* reality: that is
	// the direction that inflates availability and oversells. Too high only
	// undersells, and the quiescent reconcile at the end of this test proves
	// it still converges.
	if counterAfterReconcile < realAfterReconcile {
		t.Errorf("STALE WRITE: ReconcileCounters left the counter (%d) BELOW real active"+
			" reservations (%d) — a cross-table SUM taken before the concurrent create"+
			" committed was written back, inflating availability",
			counterAfterReconcile, realAfterReconcile)
	}

	// Assertion 2 — the consequence. Only one real slot is left (total=2, one
	// real active reservation from the blocker), so these two callers must
	// not both succeed. The exact split is deliberately not asserted: with a
	// temporarily-high counter both are correctly refused, which is safe.
	created, soldOut := 0, 0
	for _, u := range []uuid.UUID{victimA, victimB} {
		_, err := repo.CreateReservation(ctx, activityID, tierID, u, 30*time.Second, 1)
		switch {
		case err == nil:
			created++
		case errors.Is(err, appErr.ErrSoldOut):
			soldOut++
		default:
			t.Fatalf("unexpected CreateReservation error: %v", err)
		}
	}

	counterFinal := readStockCounter(t, activityID, tierID)
	realFinal := readRealActive(t, tierID)

	var confirmed, total int
	if err := testDB.QueryRow(
		`SELECT confirmed_quantity, total_quantity FROM ticket_stock WHERE activity_id = $1 AND tier_id = $2`,
		activityID, tierID,
	).Scan(&confirmed, &total); err != nil {
		t.Fatalf("read stock: %v", err)
	}

	// Assertion 2 proper — the hard invariant, counted from rows rather than
	// from the counter. Every other OVERSELL assertion in this file reads
	// ticket_stock, which this defect corrupts, so they all read clean here.
	if realFinal+confirmed > total {
		t.Fatalf(`OVERSELL PROVEN — ReconcileCounters wrote the counter below reality, and tickets
were then sold against capacity that no longer existed.

  timeline (ticket_stock.active_reservations  vs  real 'active' reservation rows)
    seed                   : counter=1  real=0   (pre-existing fixable drift)
    blocker committed      : counter=2  real=1
    after ReconcileCounters: counter=%d  real=%d   <-- stale cross-table SUM written back
    after 2 more creates   : counter=%d  real=%d   (%d created, %d sold out)

  total_quantity=%d  confirmed_quantity=%d  real_active=%d  => OVERSOLD BY %d
  ReconcileCounters returned err=<nil>, failed=[] — no error, no metric, no CHECK fired.
  Counter-based view (what every other assertion in this file checks) reads clean:
    counter=%d + confirmed=%d <= total=%d`,
			counterAfterReconcile, realAfterReconcile,
			counterFinal, realFinal, created, soldOut,
			total, confirmed, realFinal, realFinal+confirmed-total,
			counterFinal, confirmed, total)
	}

	// Assertion 3 — declining under contention must not mean never repairing.
	// Nothing is racing any more, so a second pass has to converge the counter
	// onto reality; otherwise the CAS guard would have traded one bug for a
	// permanently wedged self-healing path.
	if _, failed, err := repo.ReconcileCounters(ctx); err != nil {
		t.Fatalf("quiescent ReconcileCounters: %v", err)
	} else if len(failed) != 0 {
		t.Fatalf("quiescent ReconcileCounters reported failed tiers: %v", failed)
	}
	if counter, real := readStockCounter(t, activityID, tierID), readRealActive(t, tierID); counter != real {
		t.Errorf("self-healing did not converge once quiesced: counter=%d, real active=%d", counter, real)
	}
}

// ── CancelReservation ─────────────────────────────────────────────────────────

func TestCancelReservation_Basic(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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
	activityID, activityIDTier := insertActivity(t, 10)
	owner := insertUser(t)
	other := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, owner, 30*time.Second, 1)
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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// Create with negative TTL so expires_at is in the past.
	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, -1*time.Second, 1)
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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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

// TestCancelReservation_QuantityGreaterThanOne_ReleasesExactQuantity verifies
// that cancelling a quantity=N reservation releases exactly N units back to
// active_reservations, not 1.
func TestCancelReservation_QuantityGreaterThanOne_ReleasesExactQuantity(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 4)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	var activeBefore int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&activeBefore)
	if activeBefore != 4 {
		t.Fatalf("setup: expected active_reservations=4 before cancel, got %d", activeBefore)
	}

	if err := repo.CancelReservation(ctx, resID, userID); err != nil {
		t.Fatalf("CancelReservation: %v", err)
	}

	var active int
	testDB.QueryRow("SELECT active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&active)
	if active != 0 {
		t.Errorf("expected active_reservations=0 after releasing all 4, got %d", active)
	}
}

// ── Checkout ──────────────────────────────────────────────────────────────────

func TestCheckout_Basic(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	if _, err := testDB.Exec(`UPDATE ticket_tiers SET price_cents = 150000, currency = 'TWD' WHERE id = $1`, activityIDTier); err != nil {
		t.Fatalf("set price: %v", err)
	}
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	result, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, time.Hour, nil)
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

// TestCheckout_QuantityGreaterThanOne_AmountMultiplied verifies checkout
// snapshots amount_cents as unit price * quantity and returns Quantity in
// the result, and that a repeat (idempotent) call returns the identical
// snapshot including quantity.
func TestCheckout_QuantityGreaterThanOne_AmountMultiplied(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	if _, err := testDB.Exec(`UPDATE ticket_tiers SET price_cents = 1000, currency = 'TWD' WHERE id = $1`, activityIDTier); err != nil {
		t.Fatalf("set price: %v", err)
	}
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 4)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	result, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, time.Hour, nil)
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if result.Quantity != 4 {
		t.Errorf("expected Quantity=4, got %d", result.Quantity)
	}
	if result.AmountCents != 4000 {
		t.Errorf("expected AmountCents=4000 (1000*4), got %d", result.AmountCents)
	}

	repeat, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, time.Hour, nil)
	if err != nil {
		t.Fatalf("repeat Checkout: %v", err)
	}
	if repeat.Quantity != 4 || repeat.AmountCents != 4000 {
		t.Errorf("expected idempotent repeat to return identical snapshot, got Quantity=%d AmountCents=%d", repeat.Quantity, repeat.AmountCents)
	}
}

func TestCheckout_Idempotent_SingleOrder(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	first, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, time.Hour, nil)
	if err != nil {
		t.Fatalf("first Checkout: %v", err)
	}
	second, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, time.Hour, nil)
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
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if _, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, time.Hour, nil); err != nil {
		t.Fatalf("first Checkout: %v", err)
	}
	var firstExpiry time.Time
	testDB.QueryRow("SELECT expires_at FROM reservations WHERE id = $1", reservationID).Scan(&firstExpiry)

	if _, err := repo.Checkout(ctx, reservationID, userID, 10*time.Minute, time.Hour, nil); err != nil {
		t.Fatalf("second Checkout: %v", err)
	}
	var secondExpiry time.Time
	testDB.QueryRow("SELECT expires_at FROM reservations WHERE id = $1", reservationID).Scan(&secondExpiry)

	if !secondExpiry.After(firstExpiry) {
		t.Errorf("expected expires_at to advance, got %v then %v", firstExpiry, secondExpiry)
	}
}

// TestCheckout_RepeatedCalls_CappedByMaxHold pins the ceiling on how long one
// reservation can be held. Each checkout used to push expires_at another
// paymentTTL into the future with nothing bounding the total, so a caller on a
// timer kept stock indefinitely without ever paying: RESERVATION_TTL never
// elapsed, the cleanup worker never saw the row, and real buyers saw sold out.
// No exploit and no privilege were involved — an ordinary account calling a
// documented endpoint in a loop was enough, which is why this is inventory
// denial rather than a missing feature.
//
// The assertion is on the ceiling, not on a specific expiry value: any correct
// implementation must stop extending somewhere at or before
// created_at + maxHold, and how it gets there is its own business.
func TestCheckout_RepeatedCalls_CappedByMaxHold(t *testing.T) {
	truncateAll(t)
	activityID, tierID := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	// maxHold comfortably exceeds the reservation TTL (as any sane config must)
	// but is far below paymentTTL, so every renewal attempt below wants to push
	// well past the ceiling and must be clamped to it.
	const (
		reservationTTL = 30 * time.Second
		paymentTTL     = 5 * time.Minute
		maxHold        = 45 * time.Second
	)

	reservationID, err := repo.CreateReservation(ctx, activityID, tierID, userID, reservationTTL, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	var createdAt time.Time
	if err := testDB.QueryRow(
		`SELECT created_at FROM reservations WHERE id = $1`, reservationID,
	).Scan(&createdAt); err != nil {
		t.Fatalf("read created_at: %v", err)
	}
	ceiling := createdAt.Add(maxHold)

	// A legitimate first checkout must still buy real time, or the cap would
	// have broken the feature instead of bounding it.
	if _, err := repo.Checkout(ctx, reservationID, userID, paymentTTL, maxHold, nil); err != nil {
		t.Fatalf("first Checkout: %v", err)
	}
	var afterFirst time.Time
	testDB.QueryRow(`SELECT expires_at FROM reservations WHERE id = $1`, reservationID).Scan(&afterFirst)
	if !afterFirst.After(createdAt.Add(reservationTTL)) {
		t.Errorf("first checkout did not extend the window: expires_at=%v, original=%v",
			afterFirst, createdAt.Add(reservationTTL))
	}

	// Now hammer it the way a bot would.
	for i := 0; i < 20; i++ {
		if _, err := repo.Checkout(ctx, reservationID, userID, paymentTTL, maxHold, nil); err != nil {
			t.Fatalf("Checkout #%d: %v", i+2, err)
		}
	}

	var finalExpiry time.Time
	testDB.QueryRow(`SELECT expires_at FROM reservations WHERE id = $1`, reservationID).Scan(&finalExpiry)

	if finalExpiry.After(ceiling) {
		t.Errorf(`UNBOUNDED HOLD: 21 checkout calls pushed expires_at past the ceiling.

  created_at            : %v
  ceiling (created+%v)  : %v
  expires_at after 21x  : %v   (over by %v)

  Nothing releases this reservation: the cleanup worker only reclaims rows whose
  expires_at has passed, and each call moves that further away. The stock stays
  held for as long as the caller keeps calling.`,
			createdAt.Format(time.RFC3339Nano), maxHold, ceiling.Format(time.RFC3339Nano),
			finalExpiry.Format(time.RFC3339Nano), finalExpiry.Sub(ceiling))
	}

	// The window must not have been clawed back either — capping means "stops
	// growing", not "gets shorter".
	if finalExpiry.Before(afterFirst) {
		t.Errorf("checkout moved expires_at backwards: %v -> %v", afterFirst, finalExpiry)
	}
}

func TestCheckout_NotFound(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRepo()

	_, err := repo.Checkout(context.Background(), uuid.New(), userID, 5*time.Minute, time.Hour, nil)
	if !errors.Is(err, appErr.ErrReservationNotFound) {
		t.Errorf("expected ErrReservationNotFound, got %v", err)
	}
}

func TestCheckout_WrongUser(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	owner := insertUser(t)
	other := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, owner, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, other, 5*time.Minute, time.Hour, nil)
	if !errors.Is(err, appErr.ErrForbidden) {
		t.Errorf("expected ErrForbidden, got %v", err)
	}
}

func TestCheckout_BannedUser(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t) // starts active
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	if _, err := testDB.Exec(`UPDATE users SET status = 'banned' WHERE id = $1`, userID); err != nil {
		t.Fatalf("ban user: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, time.Hour, nil)
	if !errors.Is(err, appErr.ErrUserBanned) {
		t.Errorf("expected ErrUserBanned, got %v", err)
	}
}

func TestCheckout_AlreadyConfirmed(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := repo.ConfirmReservation(ctx, resID, userID); err != nil {
		t.Fatalf("ConfirmReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, time.Hour, nil)
	if !errors.Is(err, appErr.ErrReservationAlreadyConfirmed) {
		t.Errorf("expected ErrReservationAlreadyConfirmed, got %v", err)
	}
}

func TestCheckout_Expired(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, -1*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, time.Hour, nil)
	if !errors.Is(err, appErr.ErrReservationExpired) {
		t.Errorf("expected ErrReservationExpired, got %v", err)
	}
}

func TestCheckout_Cancelled(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	resID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := repo.CancelReservation(ctx, resID, userID); err != nil {
		t.Fatalf("CancelReservation: %v", err)
	}

	_, err = repo.Checkout(ctx, resID, userID, 5*time.Minute, time.Hour, nil)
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

	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	repo := newRepo()
	ctx := context.Background()

	reservationID, err := repo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 1)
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
			result, err := repo.Checkout(ctx, reservationID, userID, 5*time.Minute, time.Hour, nil)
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
	noKeyActivity, noKeyActivityTier := insertActivity(t, 10)
	noKeyRes, err := repo.CreateReservation(ctx, noKeyActivity, noKeyActivityTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if _, err := repo.Checkout(ctx, noKeyRes, userID, 5*time.Minute, time.Hour, nil); err != nil {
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
	keyedActivity, keyedActivityTier := insertActivity(t, 10)
	keyedRes, err := repo.CreateReservation(ctx, keyedActivity, keyedActivityTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	key := uuid.New()
	if _, err := repo.Checkout(ctx, keyedRes, userID, 5*time.Minute, time.Hour, &key); err != nil {
		t.Fatalf("Checkout with idempotencyKey: %v", err)
	}
	otherKey := uuid.New()
	if _, err := repo.Checkout(ctx, keyedRes, userID, 5*time.Minute, time.Hour, &otherKey); err != nil {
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
	firstActivity, firstActivityTier := insertActivity(t, 10)
	firstRes, err := repo.CreateReservation(ctx, firstActivity, firstActivityTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation 1: %v", err)
	}
	secondActivity, secondActivityTier := insertActivity(t, 10)
	secondRes, err := repo.CreateReservation(ctx, secondActivity, secondActivityTier, userID, 30*time.Second, 1)
	if err != nil {
		t.Fatalf("CreateReservation 2: %v", err)
	}

	sharedKey := uuid.New()
	if _, err := repo.Checkout(ctx, firstRes, userID, 5*time.Minute, time.Hour, &sharedKey); err != nil {
		t.Fatalf("first Checkout: %v", err)
	}

	_, err = repo.Checkout(ctx, secondRes, userID, 5*time.Minute, time.Hour, &sharedKey)
	if !errors.Is(err, appErr.ErrIdempotencyKeyConflict) {
		t.Errorf("expected ErrIdempotencyKeyConflict, got %v", err)
	}
}
