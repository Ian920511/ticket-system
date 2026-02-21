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

	a, err := newActivityRepo().CreateActivity(ctx, "Concert", 100)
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

	a1, err := repo.CreateActivity(ctx, "Event A", 50)
	if err != nil {
		t.Fatalf("CreateActivity a1: %v", err)
	}
	a2, err := repo.CreateActivity(ctx, "Event B", 200)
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

// ── GetActivity ───────────────────────────────────────────────────────────────

func TestGetActivity_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newActivityRepo()

	created, err := repo.CreateActivity(ctx, "Festival", 75)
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

func TestGetActivity_ReflectsReservationCounts(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	activityID := insertActivity(t, 10)
	userID := insertUser(t)

	reservationRepo := repository.NewReservationRepo(testDB)
	_, err := reservationRepo.CreateReservation(ctx, int(activityID), userID, 30*time.Second)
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
