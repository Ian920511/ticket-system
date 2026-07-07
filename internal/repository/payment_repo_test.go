// Integration tests for PaymentRepo. Shares testDB/TestMain/truncateAll/
// insertActivity/insertUser with reservation_repo_test.go (same package).
package repository_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"ticket-system/internal/repository"
)

func newPaymentRepo() *repository.PaymentRepo {
	return repository.NewPaymentRepo(testDB)
}

// checkoutOrder is a small helper: reserve + checkout an activity for a user,
// returning the resulting order ID.
func checkoutOrder(t *testing.T, activityID int64, userID uuid.UUID) int64 {
	t.Helper()
	ctx := context.Background()
	repo := newRepo()
	resID, err := repo.CreateReservation(ctx, activityID, userID, 30*time.Second)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	result, err := repo.Checkout(ctx, resID, userID, 5*time.Minute, nil)
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	return result.OrderID
}

func TestRecordWebhookEvent_Basic(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	orderID := checkoutOrder(t, activityID, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	recorded, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID:           orderID,
		Provider:          "mock",
		ProviderPaymentID: "pi_test_1",
		AmountCents:       150000,
		PaymentStatus:     repository.PaymentStatusSucceeded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent: %v", err)
	}
	if !recorded {
		t.Error("expected recorded=true for a fresh event")
	}
	if !transitioned {
		t.Error("expected transitioned=true")
	}

	var status string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&status)
	if status != "paid" {
		t.Errorf("expected order status paid, got %q", status)
	}

	var paymentCount int
	testDB.QueryRow("SELECT COUNT(*) FROM payments WHERE provider_payment_id = $1", "pi_test_1").Scan(&paymentCount)
	if paymentCount != 1 {
		t.Errorf("expected exactly 1 payments row, got %d", paymentCount)
	}
}

func TestRecordWebhookEvent_Replay(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	orderID := checkoutOrder(t, activityID, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	event := repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_replay",
		AmountCents: 150000, PaymentStatus: repository.PaymentStatusSucceeded,
	}

	recorded1, transitioned1, err := repo.RecordWebhookEvent(ctx, event)
	if err != nil {
		t.Fatalf("first RecordWebhookEvent: %v", err)
	}
	if !recorded1 || !transitioned1 {
		t.Fatalf("expected first delivery recorded=true transitioned=true, got %v/%v", recorded1, transitioned1)
	}

	recorded2, transitioned2, err := repo.RecordWebhookEvent(ctx, event)
	if err != nil {
		t.Fatalf("second (replay) RecordWebhookEvent: %v", err)
	}
	if recorded2 {
		t.Error("expected recorded=false on replay")
	}
	if transitioned2 {
		t.Error("expected transitioned=false on replay")
	}

	var count int
	testDB.QueryRow("SELECT COUNT(*) FROM payments WHERE provider_payment_id = $1", "pi_test_replay").Scan(&count)
	if count != 1 {
		t.Errorf("expected exactly 1 payments row after replay, got %d", count)
	}
}

// TestRecordWebhookEvent_OutOfOrderRefund verifies a refund event arriving
// before the payment succeeded event is a safe no-op — not an error, not an
// illegal state — and that a subsequent succeeded event still correctly
// reaches 'paid' afterward.
func TestRecordWebhookEvent_OutOfOrderRefund(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	orderID := checkoutOrder(t, activityID, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	recorded, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_refund_early",
		AmountCents: 150000, PaymentStatus: repository.PaymentStatusRefunded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent (refund): %v", err)
	}
	if !recorded {
		t.Error("expected recorded=true (this is a fresh provider_payment_id)")
	}
	if transitioned {
		t.Error("expected transitioned=false — order is still pending_payment, not paid")
	}

	var status string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&status)
	if status != "pending_payment" {
		t.Errorf("expected order to stay pending_payment, got %q", status)
	}

	// The succeeded event now arrives; the order correctly reaches paid.
	_, transitioned2, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_succeeded_late",
		AmountCents: 150000, PaymentStatus: repository.PaymentStatusSucceeded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent (succeeded): %v", err)
	}
	if !transitioned2 {
		t.Error("expected transitioned=true once the succeeded event arrives")
	}
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&status)
	if status != "paid" {
		t.Errorf("expected order status paid, got %q", status)
	}
}

// TestConcurrentRecordWebhookEvent_SameEvent is the R-11 acceptance
// criterion: 100 concurrent deliveries of the same webhook event must result
// in exactly 1 payments row and exactly 1 order transition.
func TestConcurrentRecordWebhookEvent_SameEvent(t *testing.T) {
	truncateAll(t)
	activityID := insertActivity(t, 10)
	userID := insertUser(t)
	orderID := checkoutOrder(t, activityID, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	event := repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_concurrent",
		AmountCents: 150000, PaymentStatus: repository.PaymentStatusSucceeded,
	}

	const goroutines = 100
	var wg sync.WaitGroup
	var mu sync.Mutex
	var transitionedCount int
	var errs []error

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, transitioned, err := repo.RecordWebhookEvent(ctx, event)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			}
			if transitioned {
				transitionedCount++
			}
		}()
	}
	wg.Wait()

	for i, err := range errs {
		t.Errorf("call %d: unexpected error: %v", i, err)
	}
	if transitionedCount != 1 {
		t.Errorf("expected exactly 1 call to transition the order, got %d", transitionedCount)
	}

	var count int
	testDB.QueryRow("SELECT COUNT(*) FROM payments WHERE provider_payment_id = $1", "pi_test_concurrent").Scan(&count)
	if count != 1 {
		t.Errorf("expected exactly 1 payments row, got %d", count)
	}
}
