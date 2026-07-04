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
	"ticket-system/internal/repository"
	"ticket-system/internal/retry"
)

// ── Mock types ────────────────────────────────────────────────────────────────

type mockReservationRepo struct {
	createID       uuid.UUID
	createErr      error
	confirmErr     error
	getReservation *repository.Reservation
	getErr         error
	cancelErr      error
}

func (m *mockReservationRepo) CreateReservation(_ context.Context, _ int64, _ uuid.UUID, _ time.Duration) (uuid.UUID, error) {
	return m.createID, m.createErr
}

func (m *mockReservationRepo) ConfirmReservation(_ context.Context, _ uuid.UUID, _ uuid.UUID) error {
	return m.confirmErr
}

func (m *mockReservationRepo) GetReservationByID(_ context.Context, _ uuid.UUID, _ uuid.UUID) (*repository.Reservation, error) {
	return m.getReservation, m.getErr
}

func (m *mockReservationRepo) CancelReservation(_ context.Context, _ uuid.UUID, _ uuid.UUID) error {
	return m.cancelErr
}

type mockQueue struct {
	enqueueErr  error
	waitTurnErr error
	leaveCount  int
}

func (m *mockQueue) Enqueue(_ context.Context, _ string) (queue.Token, error) {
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

// mockQueueSequence returns different enqueue errors per call.
type mockQueueSequence struct {
	enqueueErrs []error // errors returned per call; nil means success
	call        int
	leaveCount  int
}

func (m *mockQueueSequence) Enqueue(_ context.Context, _ string) (queue.Token, error) {
	idx := m.call
	m.call++
	if idx < len(m.enqueueErrs) && m.enqueueErrs[idx] != nil {
		return "", m.enqueueErrs[idx]
	}
	return "token", nil
}

func (m *mockQueueSequence) WaitTurn(_ context.Context, _ queue.Token) error { return nil }
func (m *mockQueueSequence) Leave(_ queue.Token)                              { m.leaveCount++ }
func (m *mockQueueSequence) Close()                                           {}

// ── Helpers ───────────────────────────────────────────────────────────────────

// noRetryPolicy runs only one attempt, so tests verify single-attempt behavior.
var noRetryPolicy = retry.Policy{MaxAttempts: 1}

// fastRetryPolicy allows multiple attempts with tiny backoff for retry tests.
func fastRetryPolicy(attempts int) retry.Policy {
	return retry.Policy{MaxAttempts: attempts, BaseDelay: time.Millisecond, MaxDelay: 4 * time.Millisecond}
}

func newSvc(q queue.Queue, repo *mockReservationRepo) *ReservationService {
	return NewReservationService(repo, q, 5*time.Minute, noRetryPolicy)
}

func newSvcWithPolicy(q queue.Queue, repo *mockReservationRepo, p retry.Policy) *ReservationService {
	return NewReservationService(repo, q, 5*time.Minute, p)
}

// ── CreateReservation tests ───────────────────────────────────────────────────

func TestCreateReservation_Success(t *testing.T) {
	want := uuid.New()
	q := &mockQueue{}
	repo := &mockReservationRepo{createID: want}

	got, err := newSvc(q, repo).CreateReservation(context.Background(), 1, uuid.Nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

// ErrQueueFull is retryable; with noRetryPolicy (1 attempt) it exhausts → ErrRetryExceed.
func TestCreateReservation_QueueFull(t *testing.T) {
	q := &mockQueue{enqueueErr: appErr.ErrQueueFull}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1, uuid.Nil)
	if !errors.Is(err, appErr.ErrRetryExceed) {
		t.Errorf("expected ErrRetryExceed, got %v", err)
	}
}

func TestCreateReservation_QueueClosed(t *testing.T) {
	q := &mockQueue{enqueueErr: appErr.ErrQueueClosed}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1, uuid.Nil)
	if !errors.Is(err, appErr.ErrQueueClosed) {
		t.Errorf("expected ErrQueueClosed, got %v", err)
	}
}

// ErrQueueTimeout is retryable; with noRetryPolicy (1 attempt) → ErrRetryExceed.
func TestCreateReservation_WaitTurnTimeout(t *testing.T) {
	q := &mockQueue{waitTurnErr: appErr.ErrQueueTimeout}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1, uuid.Nil)
	if !errors.Is(err, appErr.ErrRetryExceed) {
		t.Errorf("expected ErrRetryExceed, got %v", err)
	}
}

func TestCreateReservation_WaitTurnQueueClosed(t *testing.T) {
	q := &mockQueue{waitTurnErr: appErr.ErrQueueClosed}
	_, err := newSvc(q, &mockReservationRepo{}).CreateReservation(context.Background(), 1, uuid.Nil)
	if !errors.Is(err, appErr.ErrQueueClosed) {
		t.Errorf("expected ErrQueueClosed, got %v", err)
	}
}

func TestCreateReservation_SoldOut(t *testing.T) {
	q := &mockQueue{}
	repo := &mockReservationRepo{createErr: appErr.ErrSoldOut}
	_, err := newSvc(q, repo).CreateReservation(context.Background(), 1, uuid.Nil)
	if !errors.Is(err, appErr.ErrSoldOut) {
		t.Errorf("expected ErrSoldOut, got %v", err)
	}
}

func TestCreateReservation_RepoError(t *testing.T) {
	q := &mockQueue{}
	repo := &mockReservationRepo{createErr: io.ErrUnexpectedEOF}
	_, err := newSvc(q, repo).CreateReservation(context.Background(), 1, uuid.Nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("expected ErrUnexpectedEOF, got %v", err)
	}
}

func TestCreateReservation_LeavesQueueOnRepoError(t *testing.T) {
	q := &mockQueue{}
	repo := &mockReservationRepo{createErr: appErr.ErrSoldOut}
	newSvc(q, repo).CreateReservation(context.Background(), 1, uuid.Nil) //nolint:errcheck
	if q.leaveCount != 1 {
		t.Errorf("expected Leave to be called once, got %d", q.leaveCount)
	}
}

// TestCreateReservation_RetrySucceedsAfterQueueFull verifies that when the queue
// is full on the first attempt but free on the second, the service retries and succeeds.
func TestCreateReservation_RetrySucceedsAfterQueueFull(t *testing.T) {
	want := uuid.New()
	q := &mockQueueSequence{enqueueErrs: []error{appErr.ErrQueueFull, nil}}
	repo := &mockReservationRepo{createID: want}

	got, err := newSvcWithPolicy(q, repo, fastRetryPolicy(3)).CreateReservation(context.Background(), 1, uuid.Nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
	if q.call != 2 {
		t.Errorf("expected 2 enqueue calls, got %d", q.call)
	}
}

// ── ConfirmReservation tests ──────────────────────────────────────────────────

func TestConfirmReservation_Success(t *testing.T) {
	repo := &mockReservationRepo{}
	err := newSvc(&mockQueue{}, repo).ConfirmReservation(context.Background(), uuid.New(), uuid.Nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestConfirmReservation_Expired(t *testing.T) {
	repo := &mockReservationRepo{confirmErr: appErr.ErrReservationExpired}
	err := newSvc(&mockQueue{}, repo).ConfirmReservation(context.Background(), uuid.New(), uuid.Nil)
	if !errors.Is(err, appErr.ErrReservationExpired) {
		t.Errorf("expected ErrReservationExpired, got %v", err)
	}
}

func TestConfirmReservation_Drift(t *testing.T) {
	repo := &mockReservationRepo{confirmErr: appErr.ErrActiveReservationsDrift}
	err := newSvc(&mockQueue{}, repo).ConfirmReservation(context.Background(), uuid.New(), uuid.Nil)
	if !errors.Is(err, appErr.ErrActiveReservationsDrift) {
		t.Errorf("expected ErrActiveReservationsDrift, got %v", err)
	}
}
