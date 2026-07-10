package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
)

func newActivityRepo() *repository.ActivityRepo {
	return repository.NewActivityRepo(testDB)
}

// ── CreateActivity ────────────────────────────────────────────────────────────

func TestCreateActivity_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	a, err := newActivityRepo().CreateActivity(ctx, "Concert", 100, 0, "TWD")
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}

	if a.ID <= 0 {
		t.Errorf("expected positive id, got %d", a.ID)
	}
	if a.Name != "Concert" {
		t.Errorf("expected name %q, got %q", "Concert", a.Name)
	}
	if a.TotalTickets != 100 {
		t.Errorf("expected total_tickets 100, got %d", a.TotalTickets)
	}
	if a.ConfirmedTickets != 0 {
		t.Errorf("expected confirmed_tickets 0, got %d", a.ConfirmedTickets)
	}
	if a.ActiveReservations != 0 {
		t.Errorf("expected active_reservations 0, got %d", a.ActiveReservations)
	}
	if a.AvailableTickets != 100 {
		t.Errorf("expected available_tickets 100, got %d", a.AvailableTickets)
	}
}

func TestCreateActivity_MultipleActivities(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a1, err := repo.CreateActivity(ctx, "Event A", 50, 0, "TWD")
	if err != nil {
		t.Fatalf("CreateActivity a1: %v", err)
	}
	a2, err := repo.CreateActivity(ctx, "Event B", 200, 0, "TWD")
	if err != nil {
		t.Fatalf("CreateActivity a2: %v", err)
	}

	if a1.ID == a2.ID {
		t.Errorf("expected distinct IDs, got same: %d", a1.ID)
	}
	if a1.TotalTickets != 50 {
		t.Errorf("a1: expected 50 tickets, got %d", a1.TotalTickets)
	}
	if a2.TotalTickets != 200 {
		t.Errorf("a2: expected 200 tickets, got %d", a2.TotalTickets)
	}
}

func TestCreateActivity_WithPrice(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	a, err := newActivityRepo().CreateActivity(ctx, "Priced Concert", 100, 150000, "TWD")
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}
	if a.PriceCents != 150000 {
		t.Errorf("expected price_cents 150000, got %d", a.PriceCents)
	}
	if a.Currency != "TWD" {
		t.Errorf("expected currency TWD, got %q", a.Currency)
	}

	fetched, err := newActivityRepo().GetActivity(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if fetched.PriceCents != 150000 || fetched.Currency != "TWD" {
		t.Errorf("expected 150000/TWD round-trip, got %d/%q", fetched.PriceCents, fetched.Currency)
	}
}

// ── UpdateActivity ────────────────────────────────────────────────────────────

func TestUpdateActivity_ChangesPricing(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	created, err := repo.CreateActivity(ctx, "Adjustable Event", 100, 0, "TWD")
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}

	updated, err := repo.UpdateActivity(ctx, created.ID, created.Name, 100, 999999, "USD")
	if err != nil {
		t.Fatalf("UpdateActivity: %v", err)
	}
	if updated.PriceCents != 999999 {
		t.Errorf("expected price_cents 999999, got %d", updated.PriceCents)
	}
	if updated.Currency != "USD" {
		t.Errorf("expected currency USD, got %q", updated.Currency)
	}

	fetched, err := repo.GetActivity(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if fetched.PriceCents != 999999 || fetched.Currency != "USD" {
		t.Errorf("expected 999999/USD round-trip, got %d/%q", fetched.PriceCents, fetched.Currency)
	}
}

// ── GetActivity ───────────────────────────────────────────────────────────────

func TestGetActivity_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	created, err := repo.CreateActivity(ctx, "Festival", 75, 0, "TWD")
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}

	fetched, err := repo.GetActivity(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}

	if fetched.ID != created.ID {
		t.Errorf("id mismatch: got %d, want %d", fetched.ID, created.ID)
	}
	if fetched.Name != created.Name {
		t.Errorf("name mismatch: got %q, want %q", fetched.Name, created.Name)
	}
	if fetched.TotalTickets != created.TotalTickets {
		t.Errorf("total_tickets mismatch: got %d, want %d", fetched.TotalTickets, created.TotalTickets)
	}
	if fetched.AvailableTickets != created.TotalTickets {
		t.Errorf("available_tickets mismatch: got %d, want %d", fetched.AvailableTickets, created.TotalTickets)
	}
}

func TestGetActivity_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	_, err := newActivityRepo().GetActivity(ctx, 999999)
	if !errors.Is(err, appErr.ErrActivityNotFound) {
		t.Errorf("expected ErrActivityNotFound, got %v", err)
	}
}

// ── ListActivities ────────────────────────────────────────────────────────────

func TestListActivities_Empty(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	activities, hasMore, err := newActivityRepo().ListActivities(ctx, 20, nil)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if hasMore {
		t.Error("expected hasMore false")
	}
	if len(activities) != 0 {
		t.Errorf("expected 0 activities, got %d", len(activities))
	}
}

func TestListActivities_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	names := []string{"Alpha", "Beta", "Gamma"}
	for _, n := range names {
		if _, err := repo.CreateActivity(ctx, n, 10, 0, "TWD"); err != nil {
			t.Fatalf("CreateActivity %q: %v", n, err)
		}
	}

	activities, hasMore, err := repo.ListActivities(ctx, 20, nil)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if hasMore {
		t.Error("expected hasMore false")
	}
	if len(activities) != 3 {
		t.Errorf("expected 3 activities, got %d", len(activities))
	}
	// verify fields on first result
	if activities[0].TotalTickets != 10 {
		t.Errorf("expected total_tickets 10, got %d", activities[0].TotalTickets)
	}
	if activities[0].AvailableTickets != 10 {
		t.Errorf("expected available_tickets 10, got %d", activities[0].AvailableTickets)
	}
}

func TestListActivities_OrderByIDDesc(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a1, _ := repo.CreateActivity(ctx, "First", 5, 0, "TWD")
	a2, _ := repo.CreateActivity(ctx, "Second", 5, 0, "TWD")
	a3, _ := repo.CreateActivity(ctx, "Third", 5, 0, "TWD")

	activities, _, err := repo.ListActivities(ctx, 20, nil)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if len(activities) != 3 {
		t.Fatalf("expected 3 activities, got %d", len(activities))
	}
	// ORDER BY id DESC → newest first
	if activities[0].ID != a3.ID {
		t.Errorf("expected first activity id=%d (newest), got %d", a3.ID, activities[0].ID)
	}
	if activities[2].ID != a1.ID {
		t.Errorf("expected last activity id=%d (oldest), got %d", a1.ID, activities[2].ID)
	}
	_ = a2
}

func TestListActivities_Pagination(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	for i := 0; i < 3; i++ {
		if _, err := repo.CreateActivity(ctx, "Event", 10, 0, "TWD"); err != nil {
			t.Fatalf("CreateActivity %d: %v", i, err)
		}
	}

	// first page
	page1, hasMore, err := repo.ListActivities(ctx, 2, nil)
	if err != nil {
		t.Fatalf("ListActivities page1: %v", err)
	}
	if !hasMore {
		t.Error("expected hasMore true on page1")
	}
	if len(page1) != 2 {
		t.Errorf("expected 2 on page1, got %d", len(page1))
	}

	// second page, seeking from the last id on page1
	afterID := page1[len(page1)-1].ID
	page2, hasMore2, err := repo.ListActivities(ctx, 2, &afterID)
	if err != nil {
		t.Fatalf("ListActivities page2: %v", err)
	}
	if hasMore2 {
		t.Error("expected hasMore false on page2")
	}
	if len(page2) != 1 {
		t.Errorf("expected 1 on page2, got %d", len(page2))
	}
	for _, a := range page2 {
		if a.ID == page1[0].ID || a.ID == page1[1].ID {
			t.Errorf("page2 activity id=%d overlaps with page1", a.ID)
		}
	}
}

func TestListActivities_Pagination_ExactMultiple(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	for i := 0; i < 4; i++ {
		if _, err := repo.CreateActivity(ctx, "Event", 10, 0, "TWD"); err != nil {
			t.Fatalf("CreateActivity %d: %v", i, err)
		}
	}

	page1, hasMore, err := repo.ListActivities(ctx, 2, nil)
	if err != nil {
		t.Fatalf("ListActivities page1: %v", err)
	}
	if !hasMore {
		t.Error("expected hasMore true on page1")
	}
	if len(page1) != 2 {
		t.Fatalf("expected 2 on page1, got %d", len(page1))
	}

	afterID := page1[len(page1)-1].ID
	page2, hasMore2, err := repo.ListActivities(ctx, 2, &afterID)
	if err != nil {
		t.Fatalf("ListActivities page2: %v", err)
	}
	if hasMore2 {
		t.Error("expected hasMore false on page2 (exact multiple boundary)")
	}
	if len(page2) != 2 {
		t.Fatalf("expected 2 on page2, got %d", len(page2))
	}
}

func TestGetActivity_ReflectsReservationCounts(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	activityID := insertActivity(t, 10)
	userID := insertUser(t)

	reservationRepo := repository.NewReservationRepo(testDB)
	_, err := reservationRepo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	a, err := newActivityRepo().GetActivity(ctx, activityID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}

	if a.ActiveReservations != 1 {
		t.Errorf("expected active_reservations 1, got %d", a.ActiveReservations)
	}
	if a.AvailableTickets != 9 {
		t.Errorf("expected available_tickets 9, got %d", a.AvailableTickets)
	}
}
