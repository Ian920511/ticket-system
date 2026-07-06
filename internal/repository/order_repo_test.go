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

	orders, total, err := newOrderRepo().GetOrders(context.Background(), userID, 10, 0)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if orders == nil {
		t.Fatal("expected non-nil empty slice for no orders")
	}
	if len(orders) != 0 {
		t.Fatalf("expected 0 orders, got %d", len(orders))
	}
	if total != 0 {
		t.Fatalf("expected total 0, got %d", total)
	}
}

func TestGetOrders_SortedByCreatedAtDesc(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)

	base := time.Now().UTC().Add(-time.Hour)
	oldest := insertOrder(t, userID, base)
	middle := insertOrder(t, userID, base.Add(10*time.Minute))
	newest := insertOrder(t, userID, base.Add(20*time.Minute))

	orders, total, err := newOrderRepo().GetOrders(context.Background(), userID, 10, 0)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if total != 3 || len(orders) != 3 {
		t.Fatalf("expected 3 orders / total 3, got %d / %d", len(orders), total)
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

	assertPage := func(offset int, wantRes []uuid.UUID) {
		t.Helper()
		orders, total, err := repo.GetOrders(ctx, userID, 2, offset)
		if err != nil {
			t.Fatalf("GetOrders offset %d: %v", offset, err)
		}
		if total != 5 {
			t.Fatalf("offset %d: expected total 5, got %d", offset, total)
		}
		if len(orders) != len(wantRes) {
			t.Fatalf("offset %d: expected %d orders, got %d", offset, len(wantRes), len(orders))
		}
		for i, res := range wantRes {
			if orders[i].ReservationID == nil || *orders[i].ReservationID != res {
				t.Fatalf("offset %d orders[%d]: expected reservation %s, got %v", offset, i, res, orders[i].ReservationID)
			}
		}
	}

	assertPage(0, []uuid.UUID{resIDs[4], resIDs[3]})
	assertPage(2, []uuid.UUID{resIDs[2], resIDs[1]})
	assertPage(4, []uuid.UUID{resIDs[0]})

	// Beyond the last page: no rows — and because total comes from
	// COUNT(*) OVER() on returned rows, it degrades to 0 here. Documented
	// current behavior; keyset pagination (R-17) removes this quirk.
	orders, total, err := repo.GetOrders(ctx, userID, 2, 10)
	if err != nil {
		t.Fatalf("GetOrders beyond last page: %v", err)
	}
	if len(orders) != 0 || total != 0 {
		t.Fatalf("beyond last page: expected 0 orders / total 0, got %d / %d", len(orders), total)
	}
}

func TestGetOrders_UserIsolation(t *testing.T) {
	truncateAll(t)
	userA := insertUser(t)
	userB := insertUser(t)

	aRes := insertOrder(t, userA, time.Now().UTC().Add(-time.Minute))
	insertOrder(t, userB, time.Now().UTC())

	orders, total, err := newOrderRepo().GetOrders(context.Background(), userA, 10, 0)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if total != 1 || len(orders) != 1 {
		t.Fatalf("expected exactly userA's 1 order, got %d / total %d", len(orders), total)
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

	orders, total, err := newOrderRepo().GetOrders(ctx, userID, 10, 0)
	if err != nil {
		t.Fatalf("GetOrders: %v", err)
	}
	if total != 1 || len(orders) != 1 {
		t.Fatalf("expected 1 order from confirm flow, got %d / total %d", len(orders), total)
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
