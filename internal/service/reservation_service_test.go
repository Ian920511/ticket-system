package service

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/queue"
)

// ── Mock types ────────────────────────────────────────────────────────────────

type mockReservationRepo struct {
	createID   uuid.UUID
	createErr  error
	confirmErr error
}

func (m *mockReservationRepo) CreateReservation(_ context.Context, _ int, _ time.Duration) (uuid.UUID, error) {
	return m.createID, m.createErr
}

func (m *mockReservationRepo) ConfirmReservation(_ context.Context, _ uuid.UUID) error {
	return m.confirmErr
}

type mockQueue struct {
	enqueueErr  error
	waitTurnErr error
	leaveCount  int
}

func (m *mockQueue) Enqueue(_ context.Context) (queue.Token, error) {
	if m.enqueueErr != nil {
		return "", m.enqueueErr
	}
	return "token", nil
}

func (m *mockQueue) WaitTurn(_ context.Context, _ queue.Token) error {
	return m.waitTurnErr
}

func (m *mockQueue) Leave(_ queue.Token) {
	m.leaveCount++
}

func (m *mockQueue) Close() {}

// ── Helpers ───────────────────────────────────────────────────────────────────

func newSvc(q *mockQueue, repo *mockReservationRepo) *ReservationService {
	return NewReservationService(repo, q, 5*time.Minute)
}

// ── CreateReservation tests ───────────────────────────────────────────────────

func TestCreateReservation_Success(t *testing.T) {
	want := uuid.New()
	q := &mockQueue{}
	repo := &mockReservationRepo{createID: want}

	got, err := newSvc(q, repo).CreateReservation(context.Background(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCreateReservation_QueueFull(t *testing.T) {
	q := &mockQueue{enqueueErr: appErr.ErrQueueFull}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1)
	if !errors.Is(err, appErr.ErrQueueFull) {
		t.Errorf("expected ErrQueueFull, got %v", err)
	}
}

func TestCreateReservation_QueueClosed(t *testing.T) {
	q := &mockQueue{enqueueErr: appErr.ErrQueueClosed}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1)
	if !errors.Is(err, appErr.ErrQueueClosed) {
		t.Errorf("expected ErrQueueClosed, got %v", err)
	}
}

func TestCreateReservation_WaitTurnTimeout(t *testing.T) {
	q := &mockQueue{waitTurnErr: appErr.ErrQueueTimeout}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1)
	if !errors.Is(err, appErr.ErrQueueTimeout) {
		t.Errorf("expected ErrQueueTimeout, got %v", err)
	}
}

func TestCreateReservation_WaitTurnQueueClosed(t *testing.T) {
	q := &mockQueue{waitTurnErr: appErr.ErrQueueClosed}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1)
	if !errors.Is(err, appErr.ErrQueueClosed) {
		t.Errorf("expected ErrQueueClosed, got %v", err)
	}
}

func TestCreateReservation_SoldOut(t *testing.T) {
	q := &mockQueue{}
	repo := &mockReservationRepo{createErr: appErr.ErrSoldOut}
	_, err := newSvc(q, repo).CreateReservation(context.Background(), 1)
	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Errorf("expected ErrSoldOut, got %v", err)
	}
}

func TestCreateReservation_RepoError(t *testing.T) {
	q := &mockQueue{}
	repo := &mockReservationRepo{createErr: io.ErrUnexpectedEOF}
	_, err := newSvc(q, repo).CreateReservation(context.Background(), 1)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("expected ErrUnexpectedEOF, got %v", err)
	}
}

func TestCreateReservation_LeavesQueueOnRepoError(t *testing.T) {
	q := &mockQueue{}
	repo := &mockReservationRepo{createErr: appErr.ErrSoldOut}
	newSvc(q, repo).CreateReservation(context.Background(), 1) //nolint:errcheck
	if q.leaveCount != 1 {
		t.Errorf("expected Leave to be called once, got %d", q.leaveCount)
	}
}

// ── ConfirmReservation tests ──────────────────────────────────────────────────

func TestConfirmReservation_Success(t *testing.T) {
	repo := &mockReservationRepo{}
	err := newSvc(&mockQueue{}, repo).ConfirmReservation(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestConfirmReservation_Expired(t *testing.T) {
	repo := &mockReservationRepo{confirmErr: appErr.ErrReservationExpired}
	err := newSvc(&mockQueue{}, repo).ConfirmReservation(context.Background(), uuid.New())
	if !errors.Is(err, appErr.ErrReservationExpired) {
		t.Errorf("expected ErrReservationExpired, got %v", err)
	}
}

func TestConfirmReservation_SoldOut(t *testing.T) {
	repo := &mockReservationRepo{confirmErr: appErr.ErrSoldOut}
	err := newSvc(&mockQueue{}, repo).ConfirmReservation(context.Background(), uuid.New())
	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Errorf("expected ErrSoldOut, got %v", err)
	}
}
