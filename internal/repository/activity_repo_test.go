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
	return repository.NewActivityRepo(testDB, nil)
}

// defaultTier is a convenience TierInput for tests that don't care about
// specific price/currency values.
func defaultTier(name string, totalTickets int) repository.TierInput {
	return repository.TierInput{Name: name, TotalTickets: totalTickets, PriceCents: 0, Currency: "TWD"}
}

// ── CreateActivity ────────────────────────────────────────────────────────────

func TestCreateActivity_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	a, err := newActivityRepo().CreateActivity(ctx, "Concert", nil, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}

	if a.ID <= 0 {
		t.Errorf("expected positive id, got %d", a.ID)
	}
	if a.Name != "Concert" {
		t.Errorf("expected name %q, got %q", "Concert", a.Name)
	}
	if len(a.Tiers) != 1 {
		t.Fatalf("expected exactly 1 tier, got %d", len(a.Tiers))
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

// TestCreateActivity_MaxTicketsPerUser verifies the optional per-user
// purchase limit round-trips, and that omitting it (nil) means unlimited.
func TestCreateActivity_MaxTicketsPerUser(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	max := 4
	limited, err := newActivityRepo().CreateActivity(ctx, "Limited Event", &max, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}
	if limited.MaxTicketsPerUser == nil || *limited.MaxTicketsPerUser != 4 {
		t.Errorf("expected max_tickets_per_user=4, got %v", limited.MaxTicketsPerUser)
	}

	unlimited, err := newActivityRepo().CreateActivity(ctx, "Unlimited Event", nil, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity (unlimited): %v", err)
	}
	if unlimited.MaxTicketsPerUser != nil {
		t.Errorf("expected nil max_tickets_per_user, got %v", *unlimited.MaxTicketsPerUser)
	}
}

func TestCreateActivity_MultipleActivities(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a1, err := repo.CreateActivity(ctx, "Event A", nil, defaultTier("General", 50))
	if err != nil {
		t.Fatalf("CreateActivity a1: %v", err)
	}
	a2, err := repo.CreateActivity(ctx, "Event B", nil, defaultTier("General", 200))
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

	a, err := newActivityRepo().CreateActivity(ctx, "Priced Concert", nil, repository.TierInput{
		Name: "General", TotalTickets: 100, PriceCents: 150000, Currency: "TWD",
	})
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}
	if len(a.Tiers) != 1 {
		t.Fatalf("expected 1 tier, got %d", len(a.Tiers))
	}
	if a.Tiers[0].PriceCents != 150000 {
		t.Errorf("expected price_cents 150000, got %d", a.Tiers[0].PriceCents)
	}
	if a.Tiers[0].Currency != "TWD" {
		t.Errorf("expected currency TWD, got %q", a.Tiers[0].Currency)
	}

	fetched, err := newActivityRepo().GetActivity(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if len(fetched.Tiers) != 1 || fetched.Tiers[0].PriceCents != 150000 || fetched.Tiers[0].Currency != "TWD" {
		t.Errorf("expected 150000/TWD round-trip, got %+v", fetched.Tiers)
	}
}

// ── UpdateActivity ────────────────────────────────────────────────────────────

// TestUpdateActivity_ChangesNameAndLimit verifies UpdateActivity touches only
// activity-level metadata — tier data (price/capacity) is untouched, since
// that's UpdateTier's responsibility now.
func TestUpdateActivity_ChangesNameAndLimit(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	created, err := repo.CreateActivity(ctx, "Adjustable Event", nil, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}

	max := 6
	updated, err := repo.UpdateActivity(ctx, created.ID, "Renamed Event", &max)
	if err != nil {
		t.Fatalf("UpdateActivity: %v", err)
	}
	if updated.Name != "Renamed Event" {
		t.Errorf("expected name %q, got %q", "Renamed Event", updated.Name)
	}
	if updated.MaxTicketsPerUser == nil || *updated.MaxTicketsPerUser != 6 {
		t.Errorf("expected max_tickets_per_user=6, got %v", updated.MaxTicketsPerUser)
	}
	if len(updated.Tiers) != 1 || updated.Tiers[0].TotalTickets != 100 {
		t.Errorf("expected tier untouched (total_tickets=100), got %+v", updated.Tiers)
	}

	fetched, err := repo.GetActivity(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if fetched.Name != "Renamed Event" {
		t.Errorf("expected name round-trip %q, got %q", "Renamed Event", fetched.Name)
	}
}

func TestUpdateActivity_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	_, err := newActivityRepo().UpdateActivity(ctx, 999999, "Nope", nil)
	if !errors.Is(err, appErr.ErrActivityNotFound) {
		t.Errorf("expected ErrActivityNotFound, got %v", err)
	}
}

// ── CreateTier ────────────────────────────────────────────────────────────────

func TestCreateTier_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a, err := repo.CreateActivity(ctx, "Multi-Tier Concert", nil, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}

	vip, err := repo.CreateTier(ctx, a.ID, repository.TierInput{Name: "VIP", TotalTickets: 20, PriceCents: 500000, Currency: "TWD"})
	if err != nil {
		t.Fatalf("CreateTier: %v", err)
	}
	if vip.ActivityID != a.ID {
		t.Errorf("expected tier's activity_id=%d, got %d", a.ID, vip.ActivityID)
	}
	if vip.TotalTickets != 20 || vip.AvailableTickets != 20 {
		t.Errorf("expected total/available_tickets=20, got %d/%d", vip.TotalTickets, vip.AvailableTickets)
	}

	fetched, err := repo.GetActivity(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if len(fetched.Tiers) != 2 {
		t.Fatalf("expected 2 tiers after CreateTier, got %d", len(fetched.Tiers))
	}
	// Independent stock pools: activity-level totals sum both tiers.
	if fetched.TotalTickets != 120 {
		t.Errorf("expected activity total_tickets=120 (100+20), got %d", fetched.TotalTickets)
	}
}

func TestCreateTier_ActivityNotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	_, err := newActivityRepo().CreateTier(ctx, 999999, defaultTier("VIP", 10))
	if !errors.Is(err, appErr.ErrActivityNotFound) {
		t.Errorf("expected ErrActivityNotFound, got %v", err)
	}
}

// ── UpdateTier ────────────────────────────────────────────────────────────────

func TestUpdateTier_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a, err := repo.CreateActivity(ctx, "Adjustable Tier Event", nil, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}
	tierID := a.Tiers[0].ID

	updated, err := repo.UpdateTier(ctx, a.ID, tierID, repository.TierInput{
		Name: "General Admission", TotalTickets: 100, PriceCents: 999999, Currency: "USD",
	})
	if err != nil {
		t.Fatalf("UpdateTier: %v", err)
	}
	if updated.Name != "General Admission" {
		t.Errorf("expected name %q, got %q", "General Admission", updated.Name)
	}
	if updated.PriceCents != 999999 {
		t.Errorf("expected price_cents 999999, got %d", updated.PriceCents)
	}
	if updated.Currency != "USD" {
		t.Errorf("expected currency USD, got %q", updated.Currency)
	}

	fetched, err := repo.GetActivity(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if len(fetched.Tiers) != 1 || fetched.Tiers[0].PriceCents != 999999 || fetched.Tiers[0].Currency != "USD" {
		t.Errorf("expected 999999/USD round-trip, got %+v", fetched.Tiers)
	}
}

func TestUpdateTier_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a, err := repo.CreateActivity(ctx, "Event", nil, defaultTier("General", 10))
	if err != nil {
		t.Fatalf("CreateActivity: %v", err)
	}

	_, err = repo.UpdateTier(ctx, a.ID, 999999, defaultTier("General", 10))
	if !errors.Is(err, appErr.ErrTierNotFound) {
		t.Errorf("expected ErrTierNotFound, got %v", err)
	}
}

// TestUpdateTier_WrongActivity verifies that a valid tier ID paired with the
// wrong activity ID is rejected — a typo'd activity id must not silently
// touch a different activity's tier.
func TestUpdateTier_WrongActivity(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a1, err := repo.CreateActivity(ctx, "Event A", nil, defaultTier("General", 10))
	if err != nil {
		t.Fatalf("CreateActivity a1: %v", err)
	}
	a2, err := repo.CreateActivity(ctx, "Event B", nil, defaultTier("General", 10))
	if err != nil {
		t.Fatalf("CreateActivity a2: %v", err)
	}

	_, err = repo.UpdateTier(ctx, a2.ID, a1.Tiers[0].ID, defaultTier("Hijacked", 10))
	if !errors.Is(err, appErr.ErrTierNotFound) {
		t.Errorf("expected ErrTierNotFound for mismatched activity/tier pair, got %v", err)
	}
}

func TestUpdateTier_CapacityViolation(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	activityID, tierID := insertActivity(t, 10)
	userID := insertUser(t)

	reservationRepo := repository.NewReservationRepo(testDB)
	if _, err := reservationRepo.CreateReservation(context.Background(), activityID, tierID, userID, 30*time.Second, 8); err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}

	_, err := newActivityRepo().UpdateTier(ctx, activityID, tierID, repository.TierInput{
		Name: "General", TotalTickets: 5, PriceCents: 0, Currency: "TWD",
	})
	if !errors.Is(err, appErr.ErrTierCapacityViolation) {
		t.Errorf("expected ErrTierCapacityViolation, got %v", err)
	}
}

// ── GetActivity ───────────────────────────────────────────────────────────────

func TestGetActivity_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	created, err := repo.CreateActivity(ctx, "Festival", nil, defaultTier("General", 75))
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
		if _, err := repo.CreateActivity(ctx, n, nil, defaultTier("General", 10)); err != nil {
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
	if activities[0].TotalTickets != 10 {
		t.Errorf("expected total_tickets 10, got %d", activities[0].TotalTickets)
	}
	if activities[0].AvailableTickets != 10 {
		t.Errorf("expected available_tickets 10, got %d", activities[0].AvailableTickets)
	}
	if len(activities[0].Tiers) != 1 {
		t.Errorf("expected 1 tier, got %d", len(activities[0].Tiers))
	}
}

// TestListActivities_MultiTierActivity proves the two-query fetch pattern
// keeps LIMIT counting activities (not activity-tier rows), and that one
// activity's extra tier doesn't leak into a sibling activity's tier list.
func TestListActivities_MultiTierActivity(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	multi, err := repo.CreateActivity(ctx, "Multi-Tier Event", nil, defaultTier("General", 100))
	if err != nil {
		t.Fatalf("CreateActivity multi: %v", err)
	}
	if _, err := repo.CreateTier(ctx, multi.ID, defaultTier("VIP", 20)); err != nil {
		t.Fatalf("CreateTier: %v", err)
	}
	if _, err := repo.CreateActivity(ctx, "Single-Tier Event", nil, defaultTier("General", 5)); err != nil {
		t.Fatalf("CreateActivity single: %v", err)
	}

	activities, hasMore, err := repo.ListActivities(ctx, 20, nil)
	if err != nil {
		t.Fatalf("ListActivities: %v", err)
	}
	if hasMore {
		t.Error("expected hasMore false")
	}
	if len(activities) != 2 {
		t.Fatalf("expected 2 activities (not 3 activity-tier rows), got %d", len(activities))
	}
	// newest first: single-tier event was created last.
	if len(activities[0].Tiers) != 1 {
		t.Errorf("expected single-tier event to have 1 tier, got %d", len(activities[0].Tiers))
	}
	if len(activities[1].Tiers) != 2 {
		t.Errorf("expected multi-tier event to have 2 tiers, got %d", len(activities[1].Tiers))
	}
	if activities[1].TotalTickets != 120 {
		t.Errorf("expected multi-tier event total_tickets=120 (100+20), got %d", activities[1].TotalTickets)
	}
}

func TestListActivities_OrderByIDDesc(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	a1, _ := repo.CreateActivity(ctx, "First", nil, defaultTier("General", 5))
	_, _ = repo.CreateActivity(ctx, "Second", nil, defaultTier("General", 5))
	a3, _ := repo.CreateActivity(ctx, "Third", nil, defaultTier("General", 5))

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
}

func TestListActivities_Pagination(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	for i := 0; i < 3; i++ {
		if _, err := repo.CreateActivity(ctx, "Event", nil, defaultTier("General", 10)); err != nil {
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
		if _, err := repo.CreateActivity(ctx, "Event", nil, defaultTier("General", 10)); err != nil {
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

	activityID, tierID := insertActivity(t, 10)
	userID := insertUser(t)

	reservationRepo := repository.NewReservationRepo(testDB)
	_, err := reservationRepo.CreateReservation(ctx, activityID, tierID, userID, 30*time.Second, 1)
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
