package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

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
	activityID := insertActivity(t, 10)
	resID := uuid.New()
	if _, err := testDB.Exec(
		`INSERT INTO reservations (id, user_id, activity_id, status, expires_at)
		 VALUES ($1, $2, $3, 'confirmed', now() + interval '1 hour')`,
		resID, userID, activityID,
	); err != nil {
		t.Fatalf("insertOrder reservation: %v", err)
	}
	if _, err := testDB.Exec(
		`INSERT INTO orders (user_id, activity_id, status, reservation_id, created_at)
		 VALUES ($1, $2, 'created', $3, $4)`,
		userID, activityID, resID, createdAt,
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
	activityID := insertActivity(t, 5)
	if _, err := testDB.Exec(`UPDATE activities SET price_cents = 250000, currency = 'TWD' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("set price: %v", err)
	}

	ctx := context.Background()
	resID, err := newRepo().CreateReservation(ctx, activityID, userID, time.Minute)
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
	if orders[0].AmountCents != 250000 {
		t.Errorf("expected amount_cents 250000, got %d", orders[0].AmountCents)
	}
	if orders[0].Currency != "TWD" {
		t.Errorf("expected currency TWD, got %q", orders[0].Currency)
	}
	if orders[0].ReservationID == nil || *orders[0].ReservationID != resID {
		t.Errorf("expected reservation %s, got %v", resID, orders[0].ReservationID)
	}
}
