package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
)

func newOrderRepo() *repository.OrderRepo {
	return repository.NewOrderRepo(testDB)
}

// insertOrder seeds a confirmed reservation (with its own activity, so the
// user+activity confirmed unique index never collides) plus the order that
// references it. created_at is controlled so ORDER BY created_at DESC
// assertions are deterministic. Returns the reservation ID.
func insertOrder(t *testing.T, userID uuid.UUID, createdAt time.Time) uuid.UUID {
	t.Helper()
	activityID, activityIDTier := insertActivity(t, 10)
	resID := uuid.New()
	if _, err := testDB.Exec(
		`INSERT INTO reservations (id, user_id, activity_id, tier_id, status, expires_at)
		 VALUES ($1, $2, $3, $4, 'confirmed', now() + interval '1 hour')`,
		resID, userID, activityID, activityIDTier,
	); err != nil {
		t.Fatalf("insertOrder reservation: %v", err)
	}
	if _, err := testDB.Exec(
		`INSERT INTO orders (user_id, activity_id, tier_id, status, reservation_id, created_at)
		 VALUES ($1, $2, $3, 'created', $4, $5)`,
		userID, activityID, activityIDTier, resID, createdAt,
	); err != nil {
		t.Fatalf("insertOrder order: %v", err)
	}
	return resID
}

func TestGetOrders_Empty(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)

	orders, hasMore, err := newOrderRepo().GetOrders(context.Background(), userID, 10, nil, nil)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if orders == nil {
		t.Fatal("expected non-nil empty slice for no orders")
	}
	if len(orders) != 0 {
		t.Fatalf("expected 0 orders, got %d", len(orders))
	}
	if hasMore {
		t.Error("expected hasMore false")
	}
}

func TestGetOrders_SortedByCreatedAtDesc(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)

	base := time.Now().UTC().Add(-time.Hour)
	oldest := insertOrder(t, userID, base)
	middle := insertOrder(t, userID, base.Add(10*time.Minute))
	newest := insertOrder(t, userID, base.Add(20*time.Minute))

	orders, hasMore, err := newOrderRepo().GetOrders(context.Background(), userID, 10, nil, nil)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if hasMore || len(orders) != 3 {
		t.Fatalf("expected 3 orders / hasMore false, got %d / %v", len(orders), hasMore)
	}

	want := []uuid.UUID{newest, middle, oldest}
	for i, res := range want {
		if orders[i].ReservationID == nil || *orders[i].ReservationID != res {
			t.Fatalf("orders[%d]: expected reservation %s, got %v", i, res, orders[i].ReservationID)
		}
	}

	// Field mapping sanity on the newest row.
	if orders[0].Status != "created" {
		t.Errorf("expected status 'created', got %q", orders[0].Status)
	}
	if orders[0].ID == 0 || orders[0].ActivityID == 0 {
		t.Errorf("expected non-zero id/activity_id, got %d/%d", orders[0].ID, orders[0].ActivityID)
	}
	if !orders[0].CreatedAt.After(orders[2].CreatedAt) {
		t.Errorf("expected newest created_at %v after oldest %v", orders[0].CreatedAt, orders[2].CreatedAt)
	}
}

func TestGetOrders_Pagination(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)

	base := time.Now().UTC().Add(-time.Hour)
	resIDs := make([]uuid.UUID, 5) // index 0 = oldest … 4 = newest
	for i := range resIDs {
		resIDs[i] = insertOrder(t, userID, base.Add(time.Duration(i)*time.Minute))
	}

	repo := newOrderRepo()
	ctx := context.Background()

	// Walk the pages using the cursor from the previous page, like a real client would.
	page1, hasMore1, err := repo.GetOrders(ctx, userID, 2, nil, nil)
	if err != nil {
		t.Fatalf("GetOrders page1: %v", err)
	}
	if !hasMore1 || len(page1) != 2 {
		t.Fatalf("page1: expected 2 orders / hasMore true, got %d / %v", len(page1), hasMore1)
	}
	assertReservations(t, "page1", page1, []uuid.UUID{resIDs[4], resIDs[3]})

	cursor1CreatedAt, cursor1ID := page1[1].CreatedAt, page1[1].ID
	page2, hasMore2, err := repo.GetOrders(ctx, userID, 2, &cursor1CreatedAt, &cursor1ID)
	if err != nil {
		t.Fatalf("GetOrders page2: %v", err)
	}
	if !hasMore2 || len(page2) != 2 {
		t.Fatalf("page2: expected 2 orders / hasMore true, got %d / %v", len(page2), hasMore2)
	}
	assertReservations(t, "page2", page2, []uuid.UUID{resIDs[2], resIDs[1]})

	cursor2CreatedAt, cursor2ID := page2[1].CreatedAt, page2[1].ID
	page3, hasMore3, err := repo.GetOrders(ctx, userID, 2, &cursor2CreatedAt, &cursor2ID)
	if err != nil {
		t.Fatalf("GetOrders page3: %v", err)
	}
	if hasMore3 || len(page3) != 1 {
		t.Fatalf("page3: expected 1 order / hasMore false, got %d / %v", len(page3), hasMore3)
	}
	assertReservations(t, "page3", page3, []uuid.UUID{resIDs[0]})

	// Continuing past the last row (using its own cursor) is the new design's
	// clean terminal state: 0 rows, hasMore false, no error — replacing the
	// old "total degrades to 0" quirk this endpoint used to have.
	lastCreatedAt, lastID := page3[0].CreatedAt, page3[0].ID
	orders, hasMore, err := repo.GetOrders(ctx, userID, 2, &lastCreatedAt, &lastID)
	if err != nil {
		t.Fatalf("GetOrders past last row: %v", err)
	}
	if len(orders) != 0 || hasMore {
		t.Fatalf("past last row: expected 0 orders / hasMore false, got %d / %v", len(orders), hasMore)
	}
}

func assertReservations(t *testing.T, label string, orders []repository.Order, wantRes []uuid.UUID) {
	t.Helper()
	for i, res := range wantRes {
		if orders[i].ReservationID == nil || *orders[i].ReservationID != res {
			t.Fatalf("%s orders[%d]: expected reservation %s, got %v", label, i, res, orders[i].ReservationID)
		}
	}
}

func TestGetOrders_CursorTieBreakOnEqualCreatedAt(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)

	same := time.Now().UTC().Add(-time.Hour)
	first := insertOrder(t, userID, same)
	second := insertOrder(t, userID, same)

	repo := newOrderRepo()
	ctx := context.Background()

	// With identical created_at, id DESC must break the tie deterministically.
	all, hasMore, err := repo.GetOrders(ctx, userID, 10, nil, nil)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if hasMore || len(all) != 2 {
		t.Fatalf("expected 2 orders / hasMore false, got %d / %v", len(all), hasMore)
	}
	if all[0].ID <= all[1].ID {
		t.Fatalf("expected orders[0].ID > orders[1].ID (id DESC tie-break), got %d, %d", all[0].ID, all[1].ID)
	}

	// Paginating one at a time across the tie must return each exactly once —
	// no duplicate, no skip.
	page1, hasMore1, err := repo.GetOrders(ctx, userID, 1, nil, nil)
	if err != nil {
		t.Fatalf("GetOrders page1: %v", err)
	}
	if !hasMore1 || len(page1) != 1 {
		t.Fatalf("page1: expected 1 order / hasMore true, got %d / %v", len(page1), hasMore1)
	}

	cursorCreatedAt, cursorID := page1[0].CreatedAt, page1[0].ID
	page2, hasMore2, err := repo.GetOrders(ctx, userID, 1, &cursorCreatedAt, &cursorID)
	if err != nil {
		t.Fatalf("GetOrders page2: %v", err)
	}
	if hasMore2 || len(page2) != 1 {
		t.Fatalf("page2: expected 1 order / hasMore false, got %d / %v", len(page2), hasMore2)
	}
	if page1[0].ID == page2[0].ID {
		t.Fatalf("page2 returned the same order as page1 (id=%d): tie-break duplicated a row", page1[0].ID)
	}

	seen := map[uuid.UUID]bool{}
	for _, o := range []repository.Order{page1[0], page2[0]} {
		if o.ReservationID != nil {
			seen[*o.ReservationID] = true
		}
	}
	if !seen[first] || !seen[second] {
		t.Fatalf("expected both reservations %s and %s to be seen exactly once, got %v", first, second, seen)
	}
}

func TestGetOrders_UserIsolation(t *testing.T) {
	truncateAll(t)
	userA := insertUser(t)
	userB := insertUser(t)

	aRes := insertOrder(t, userA, time.Now().UTC().Add(-time.Minute))
	insertOrder(t, userB, time.Now().UTC())

	orders, hasMore, err := newOrderRepo().GetOrders(context.Background(), userA, 10, nil, nil)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if hasMore || len(orders) != 1 {
		t.Fatalf("expected exactly userA's 1 order, got %d / hasMore %v", len(orders), hasMore)
	}
	if orders[0].ReservationID == nil || *orders[0].ReservationID != aRes {
		t.Fatalf("expected userA reservation %s, got %v", aRes, orders[0].ReservationID)
	}
}

// TestGetOrders_ViaConfirmFlow reads back an order produced by the real
// write path (CreateReservation → ConfirmReservation) instead of direct SQL.
func TestGetOrders_ViaConfirmFlow(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	activityID, activityIDTier := insertActivity(t, 5)
	if _, err := testDB.Exec(`UPDATE ticket_tiers SET price_cents = 250000, currency = 'TWD' WHERE id = $1`, activityIDTier); err != nil {
		t.Fatalf("set price: %v", err)
	}

	ctx := context.Background()
	resID, err := newRepo().CreateReservation(ctx, activityID, activityIDTier, userID, time.Minute, 2)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if err := newRepo().ConfirmReservation(ctx, resID, userID); err != nil {
		t.Fatalf("ConfirmReservation: %v", err)
	}

	orders, hasMore, err := newOrderRepo().GetOrders(ctx, userID, 10, nil, nil)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if hasMore || len(orders) != 1 {
		t.Fatalf("expected 1 order from confirm flow, got %d / hasMore %v", len(orders), hasMore)
	}
	if orders[0].Status != "created" {
		t.Errorf("expected status 'created', got %q", orders[0].Status)
	}
	if orders[0].ActivityID != activityID {
		t.Errorf("expected activity %d, got %d", activityID, orders[0].ActivityID)
	}
	// quantity=2, so amount_cents must be the unit price (250000) times 2 —
	// this is the only test proving Order.Quantity round-trips through
	// GetOrders' SELECT/Scan, not just the repo-internal SQL.
	if orders[0].Quantity != 2 {
		t.Errorf("expected quantity 2, got %d", orders[0].Quantity)
	}
	if orders[0].AmountCents != 500000 {
		t.Errorf("expected amount_cents 500000 (250000*2), got %d", orders[0].AmountCents)
	}
	if orders[0].Currency != "TWD" {
		t.Errorf("expected currency TWD, got %q", orders[0].Currency)
	}
	if orders[0].ReservationID == nil || *orders[0].ReservationID != resID {
		t.Errorf("expected reservation %s, got %v", resID, orders[0].ReservationID)
	}
}

// ── GetRefundableOrder ────────────────────────────────────────────────────────

func TestGetRefundableOrder_Paid(t *testing.T) {
	truncateAll(t)
	activityID, tierID := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, _ := paidOrder(t, activityID, tierID, userID)

	got, err := newOrderRepo().GetRefundableOrder(context.Background(), orderID, userID)
	if err != nil {
		t.Fatalf("GetRefundableOrder: %v", err)
	}
	if got.ProviderPaymentID == "" {
		t.Error("expected the succeeded payment's provider_payment_id, got empty")
	}
}

func TestGetRefundableOrder_NotFound(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)

	_, err := newOrderRepo().GetRefundableOrder(context.Background(), 999999, userID)
	if !errors.Is(err, appErr.ErrOrderNotFound) {
		t.Errorf("expected ErrOrderNotFound, got %v", err)
	}
}

func TestGetRefundableOrder_WrongUser(t *testing.T) {
	truncateAll(t)
	activityID, tierID := insertActivity(t, 10)
	owner := insertUser(t)
	stranger := insertUser(t)
	orderID, _ := paidOrder(t, activityID, tierID, owner)

	_, err := newOrderRepo().GetRefundableOrder(context.Background(), orderID, stranger)
	if !errors.Is(err, appErr.ErrForbidden) {
		t.Errorf("expected ErrForbidden for a different user's order, got %v", err)
	}
}

// TestGetRefundableOrder_NotPaid covers an order that exists and belongs to the
// caller but has no succeeded payment: refundability is a property of the
// payment, not of ownership.
func TestGetRefundableOrder_NotPaid(t *testing.T) {
	truncateAll(t)
	activityID, tierID := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, _ := checkoutOrder(t, activityID, tierID, userID) // pending_payment, never paid

	_, err := newOrderRepo().GetRefundableOrder(context.Background(), orderID, userID)
	if !errors.Is(err, appErr.ErrOrderNotRefundable) {
		t.Errorf("expected ErrOrderNotRefundable for an unpaid order, got %v", err)
	}
}

// TestPayments_SecondSucceededChargeRejected replaces an earlier test that
// asserted which of two succeeded charges a refund would pick. That question no
// longer arises: idx_payments_order_succeeded makes the second charge
// impossible to record, so the tie-break it was pinning is unreachable by
// construction rather than merely unlikely.
//
// The rule was previously emergent — it held only because checkout passes a
// per-order idempotency key, so repeat calls resolve to one intent. That
// guarantee lives in the provider adapter and the schema said nothing, which is
// the arrangement this project keeps finding on the wrong end of: an invariant
// maintained by whoever happens to be upstream. Now the database refuses.
//
// GetRefundableOrder keeps its ORDER BY p.id LIMIT 1 despite this, and the
// reason is specific rather than reflexive: a CONCURRENTLY-built index that
// fails part-way is left INVALID and enforces nothing, while goose still
// records the migration as applied (docs/runbook.md section 6, observed on this
// project). The ordering is what stands between that silent state and a refund
// that picks differently on two runs. It is deliberately not directly testable
// here, because constructing its premise means defeating the constraint.
func TestPayments_SecondSucceededChargeRejected(t *testing.T) {
	truncateAll(t)
	activityID, tierID := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := paidOrder(t, activityID, tierID, userID)

	// Bypasses RecordWebhookEvent deliberately. That path already refuses a
	// second charge for its own reasons — Decision 24's order-status guard
	// no-ops once the order has left pending_payment — so going through it
	// would prove the application logic, not the constraint. Writing straight
	// to the table is the only way to ask whether the database itself refuses.
	_, err := testDB.Exec(
		`INSERT INTO payments (order_id, provider, provider_payment_id, amount_cents, status)
		 VALUES ($1, 'mock', 'pi_second_charge', $2, 'succeeded')`,
		orderID, amountCents,
	)
	if err == nil {
		t.Fatal("a second succeeded payment was accepted — nothing in the schema stops one order being charged twice")
	}
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "23505" ||
		pqErr.Constraint != "idx_payments_order_succeeded" {
		t.Fatalf("expected unique violation on idx_payments_order_succeeded, got %v", err)
	}

	// A 'failed' charge on the same order stays legal: declines repeat, and the
	// index is partial precisely so they can.
	if _, err := testDB.Exec(
		`INSERT INTO payments (order_id, provider, provider_payment_id, amount_cents, status)
		 VALUES ($1, 'mock', 'pi_declined', $2, 'failed')`,
		orderID, amountCents,
	); err != nil {
		t.Errorf("the partial index rejected a failed charge, which must stay repeatable: %v", err)
	}

	// The order is still refundable against its one surviving charge.
	if _, err := newOrderRepo().GetRefundableOrder(context.Background(), orderID, userID); err != nil {
		t.Errorf("GetRefundableOrder after the rejected charge: %v", err)
	}
}
