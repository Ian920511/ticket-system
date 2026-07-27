// Integration tests for PaymentRepo. Shares testDB/TestMain/truncateAll/
// insertActivity/insertUser with reservation_repo_test.go (same package).
package repository_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
)

func newPaymentRepo() *repository.PaymentRepo {
	return repository.NewPaymentRepo(testDB)
}

// checkoutOrder is a small helper: reserve + checkout an activity/tier for a
// user, returning the resulting order ID and the amount it snapshotted.
//
// The amount is returned rather than left to callers to hardcode because
// RecordWebhookEvent now rejects events whose amount disagrees with the order.
// A literal that merely happens to equal the fixture price would couple every
// money test to insertTier's default and hide the next amount defect the same
// way the last one hid.
func checkoutOrder(t *testing.T, activityID, tierID int64, userID uuid.UUID) (orderID int64, amountCents int64) {
	t.Helper()
	return checkoutOrderWithQuantity(t, activityID, tierID, userID, 1)
}

// paidOrder is a small helper: reserve + checkout + deliver a succeeded
// webhook for a user, returning the resulting order ID already in 'paid'
// state (reservation confirmed, stock moved to confirmed_quantity), together
// with the order's amount.
func paidOrder(t *testing.T, activityID, tierID int64, userID uuid.UUID) (orderID int64, amountCents int64) {
	t.Helper()
	return paidOrderWithQuantity(t, activityID, tierID, userID, 1)
}

// checkoutOrderWithQuantity is checkoutOrder generalized to a caller-chosen
// quantity, kept separate so checkoutOrder's existing callers stay untouched.
func checkoutOrderWithQuantity(t *testing.T, activityID, tierID int64, userID uuid.UUID, quantity int64) (orderID int64, amountCents int64) {
	t.Helper()
	ctx := context.Background()
	repo := newRepo()
	resID, err := repo.CreateReservation(ctx, activityID, tierID, userID, 30*time.Second, quantity)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	result, err := repo.Checkout(ctx, resID, userID, 5*time.Minute, time.Hour, nil)
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	return result.OrderID, result.AmountCents
}

// paidOrderWithQuantity is paidOrder generalized to a caller-chosen quantity,
// kept separate so paidOrder's existing callers stay untouched.
func paidOrderWithQuantity(t *testing.T, activityID, tierID int64, userID uuid.UUID, quantity int64) (orderID int64, amountCents int64) {
	t.Helper()
	ctx := context.Background()
	orderID, amountCents = checkoutOrderWithQuantity(t, activityID, tierID, userID, quantity)
	payRepo := newPaymentRepo()
	_, transitioned, err := payRepo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: fmt.Sprintf("pi_paid_qty_%d", orderID),
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent (succeeded): %v", err)
	}
	if !transitioned {
		t.Fatalf("expected order %d to transition to paid", orderID)
	}
	return orderID, amountCents
}

func TestRecordWebhookEvent_Basic(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	recorded, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID:           orderID,
		Provider:          "mock",
		ProviderPaymentID: "pi_test_1",
		AmountCents:       amountCents,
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

	var reservationStatus string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)
	if reservationStatus != "confirmed" {
		t.Errorf("expected reservation status confirmed, got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 1 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=1 active_reservations=0, got %d/%d", confirmedQty, activeRes)
	}
}

// TestRecordWebhookEvent_QuantityGreaterThanOne_ConfirmsExactQuantity
// verifies the webhook-driven confirm path (recordSucceededPayment) moves
// exactly N units of stock for a quantity=N checkout, not 1.
func TestRecordWebhookEvent_QuantityGreaterThanOne_ConfirmsExactQuantity(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	if _, err := testDB.Exec(`UPDATE ticket_tiers SET price_cents = 1000 WHERE id = $1`, activityIDTier); err != nil {
		t.Fatalf("set price: %v", err)
	}
	userID := insertUser(t)
	orderID, amountCents := checkoutOrderWithQuantity(t, activityID, activityIDTier, userID, 3)
	if amountCents != 3000 {
		t.Fatalf("setup: expected checkout amount_cents=3000, got %d", amountCents)
	}
	repo := newPaymentRepo()
	ctx := context.Background()

	_, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_qty_succeed",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent: %v", err)
	}
	if !transitioned {
		t.Error("expected transitioned=true")
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 3 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=3 active_reservations=0, got %d/%d", confirmedQty, activeRes)
	}

	var orderAmount int64
	testDB.QueryRow("SELECT amount_cents FROM orders WHERE id = $1", orderID).Scan(&orderAmount)
	if orderAmount != 3000 {
		t.Errorf("expected orders.amount_cents=3000, got %d", orderAmount)
	}
}

// TestRecordWebhookEvent_PaymentFailedDoesNotTouchReservationOrStock verifies
// a failed payment leaves the reservation and stock exactly as checkout left
// them — only the order transitions.
func TestRecordWebhookEvent_PaymentFailedDoesNotTouchReservationOrStock(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	_, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_failed",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusFailed,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent: %v", err)
	}
	if !transitioned {
		t.Error("expected transitioned=true")
	}

	var orderStatus, reservationStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)
	if orderStatus != "payment_failed" {
		t.Errorf("expected order status payment_failed, got %q", orderStatus)
	}
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)
	if reservationStatus != "active" {
		t.Errorf("expected reservation to stay active, got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 0 || activeRes != 1 {
		t.Errorf("expected confirmed_quantity=0 active_reservations=1 (unchanged), got %d/%d", confirmedQty, activeRes)
	}
}

// TestRecordWebhookEvent_SucceededAfterExpired_Blocked is the illegal-transition
// acceptance criterion: once an order is expired, a succeeded event must not
// move it to paid — the WHERE guard blocks it, not application logic.
func TestRecordWebhookEvent_SucceededAfterExpired_Blocked(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	if _, err := testDB.Exec("UPDATE orders SET status = 'expired' WHERE id = $1", orderID); err != nil {
		t.Fatalf("seed expired order: %v", err)
	}

	_, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_late_succeed",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent: %v", err)
	}
	if transitioned {
		t.Error("expected transitioned=false — order already expired")
	}

	var orderStatus, reservationStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)
	if orderStatus != "expired" {
		t.Errorf("expected order to stay expired, got %q", orderStatus)
	}
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)
	if reservationStatus != "active" {
		t.Errorf("expected reservation untouched (still active), got %q", reservationStatus)
	}
}

// TestRecordWebhookEvent_SucceededAfterFailed_DoesNotConfirmReservation covers
// the most common real-world payment retry flow: a decline followed by a
// successful retry on the same still-active reservation. The second event
// must not confirm the reservation or consume stock, since the order can
// never reach paid once payment_failed has landed. See Decision 24.
func TestRecordWebhookEvent_SucceededAfterFailed_DoesNotConfirmReservation(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	_, transitioned1, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_decline",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusFailed,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent (failed): %v", err)
	}
	if !transitioned1 {
		t.Fatal("expected first event to transition order to payment_failed")
	}

	_, transitioned2, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_retry_succeed",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent (succeeded retry): %v", err)
	}
	if transitioned2 {
		t.Error("expected transitioned=false — order already payment_failed, not pending_payment")
	}

	var orderStatus, reservationStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)
	if orderStatus != "payment_failed" {
		t.Errorf("expected order to stay payment_failed, got %q", orderStatus)
	}
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)
	if reservationStatus != "active" {
		t.Errorf("expected reservation to stay active (not wrongly confirmed), got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 0 || activeRes != 1 {
		t.Errorf("expected stock untouched (confirmed_quantity=0 active_reservations=1), got %d/%d", confirmedQty, activeRes)
	}
}

func TestRecordWebhookEvent_Replay(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	event := repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_replay",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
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
// assertAtMostOneSucceededPayment pins the invariant behind
// idx_payments_order_succeeded: however many charges are thrown at one order,
// only one may land as succeeded. Everything else about a double charge —
// which one a refund reverses, what the customer sees on their statement —
// follows from whether this holds.
func assertAtMostOneSucceededPayment(t *testing.T, orderID int64) {
	t.Helper()
	var n int
	if err := testDB.QueryRow(
		`SELECT count(*) FROM payments WHERE order_id = $1 AND status = 'succeeded'`, orderID,
	).Scan(&n); err != nil {
		t.Fatalf("count succeeded payments: %v", err)
	}
	if n > 1 {
		t.Errorf("order %d has %d succeeded payments — the customer was charged more than once", orderID, n)
	}
}

// setPriceCents fixes a tier's unit price so a test can reason about the exact
// order amount a checkout will snapshot.
func setPriceCents(t *testing.T, tierID, priceCents int64) {
	t.Helper()
	if _, err := testDB.Exec(
		`UPDATE ticket_tiers SET price_cents = $2, currency = 'TWD' WHERE id = $1`,
		tierID, priceCents,
	); err != nil {
		t.Fatalf("set price_cents: %v", err)
	}
}

// TestRecordWebhookEvent_AmountMismatch_Rejected pins the trust boundary at the
// payment webhook. The event's amount_cents was previously written to the
// payments row verbatim and never compared with anything, so a signed event
// claiming any amount at all would confirm the reservation and move the stock:
// the whole money path reduced to "the HMAC verified, therefore believe the
// payload". Underpaying by a single cent is the cheapest way to state that.
//
// Rejecting is deliberately fail-closed. It leaves an order that the provider
// considers settled sitting unpaid on our side, which needs a human — but that
// is the outcome you want from a money discrepancy, rather than silently
// accepting whatever figure arrived.
func TestRecordWebhookEvent_AmountMismatch_Rejected(t *testing.T) {
	truncateAll(t)
	activityID, tierID := insertActivity(t, 10)
	setPriceCents(t, tierID, 1000)
	userID := insertUser(t)

	orderID, amountCents := checkoutOrderWithQuantity(t, activityID, tierID, userID, 1)
	if amountCents != 1000 {
		t.Fatalf("setup: expected order amount 1000, got %d", amountCents)
	}

	repo := newPaymentRepo()
	ctx := context.Background()

	_, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID:           orderID,
		Provider:          "mock",
		ProviderPaymentID: "pi_underpaid",
		AmountCents:       amountCents - 1,
		PaymentStatus:     repository.PaymentStatusSucceeded,
	})
	if !errors.Is(err, appErr.ErrPaymentAmountMismatch) {
		t.Fatalf("expected ErrPaymentAmountMismatch for an event %d cents short of the order, got err=%v transitioned=%v",
			1, err, transitioned)
	}

	// Nothing may have moved: not the order, not the reservation, not the stock.
	var orderStatus string
	testDB.QueryRow(`SELECT status FROM orders WHERE id = $1`, orderID).Scan(&orderStatus)
	if orderStatus != "pending_payment" {
		t.Errorf("order status changed on a rejected event: got %q, want pending_payment", orderStatus)
	}
	var confirmed int
	testDB.QueryRow(
		`SELECT confirmed_quantity FROM ticket_stock WHERE activity_id = $1 AND tier_id = $2`,
		activityID, tierID,
	).Scan(&confirmed)
	if confirmed != 0 {
		t.Errorf("stock was confirmed on a rejected event: confirmed_quantity=%d, want 0", confirmed)
	}
	var payments int
	testDB.QueryRow(`SELECT count(*) FROM payments WHERE order_id = $1`, orderID).Scan(&payments)
	if payments != 0 {
		t.Errorf("a rejected event left %d payments row(s) behind, want 0", payments)
	}
}

// TestRecordWebhookEvent_AmountMismatch_DoesNotConsumeIdempotencySlot guards the
// subtlety that makes the rejection safe to retry. Idempotency is keyed on
// provider_payment_id, and that row is inserted before the transition runs — so
// if a rejected event kept its payments row, the provider's corrected redelivery
// of the *same* payment would be read as a replay and skipped forever, turning a
// validation failure into a permanently stuck order.
func TestRecordWebhookEvent_AmountMismatch_DoesNotConsumeIdempotencySlot(t *testing.T) {
	truncateAll(t)
	activityID, tierID := insertActivity(t, 10)
	setPriceCents(t, tierID, 1000)
	userID := insertUser(t)

	orderID, amountCents := checkoutOrderWithQuantity(t, activityID, tierID, userID, 1)
	repo := newPaymentRepo()
	ctx := context.Background()
	const paymentID = "pi_retried"

	if _, _, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: paymentID,
		AmountCents: amountCents - 1, PaymentStatus: repository.PaymentStatusSucceeded,
	}); !errors.Is(err, appErr.ErrPaymentAmountMismatch) {
		t.Fatalf("setup: expected the wrong-amount delivery to be rejected, got %v", err)
	}

	// Same provider_payment_id, now with the correct amount: must be treated as
	// a first delivery, not a replay.
	recorded, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: paymentID,
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
	})
	if err != nil {
		t.Fatalf("corrected redelivery: %v", err)
	}
	if !recorded || !transitioned {
		t.Fatalf("corrected redelivery was swallowed as a replay: recorded=%v transitioned=%v", recorded, transitioned)
	}

	var orderStatus string
	testDB.QueryRow(`SELECT status FROM orders WHERE id = $1`, orderID).Scan(&orderStatus)
	if orderStatus != "paid" {
		t.Errorf("expected order paid after corrected redelivery, got %q", orderStatus)
	}
}

func TestRecordWebhookEvent_OutOfOrderRefund(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	recorded, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_refund_early",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusRefunded,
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
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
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

// TestRecordWebhookEvent_RefundHappyPath is the R-13 happy path: a refund
// event arriving when the order genuinely is 'paid' cancels the reservation,
// releases the confirmed stock, and refunds the order — all atomically.
func TestRecordWebhookEvent_RefundHappyPath(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := paidOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	recorded, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_refund_1",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusRefunded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent (refund): %v", err)
	}
	if !recorded {
		t.Error("expected recorded=true for a fresh event")
	}
	if !transitioned {
		t.Error("expected transitioned=true")
	}

	var orderStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)
	if orderStatus != "refunded" {
		t.Errorf("expected order status refunded, got %q", orderStatus)
	}

	var reservationStatus string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)
	if reservationStatus != "cancelled" {
		t.Errorf("expected reservation status cancelled, got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 0 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=0 active_reservations=0, got %d/%d", confirmedQty, activeRes)
	}
}

// TestRecordWebhookEvent_RefundHappyPath_QuantityGreaterThanOne extends
// TestRecordWebhookEvent_RefundHappyPath to a quantity=N order: refunding
// must release exactly N units of confirmed_quantity, not 1.
func TestRecordWebhookEvent_RefundHappyPath_QuantityGreaterThanOne(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := paidOrderWithQuantity(t, activityID, activityIDTier, userID, 4)
	repo := newPaymentRepo()
	ctx := context.Background()

	var confirmedBefore int
	testDB.QueryRow("SELECT confirmed_quantity FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedBefore)
	if confirmedBefore != 4 {
		t.Fatalf("setup: expected confirmed_quantity=4 before refund, got %d", confirmedBefore)
	}

	_, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_refund_qty",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusRefunded,
	})
	if err != nil {
		t.Fatalf("RecordWebhookEvent (refund): %v", err)
	}
	if !transitioned {
		t.Error("expected transitioned=true")
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 0 || activeRes != 0 {
		t.Errorf("expected all 4 units released (confirmed_quantity=0 active_reservations=0), got %d/%d", confirmedQty, activeRes)
	}
}

// TestRecordWebhookEvent_DoubleRefund_DistinctEvents_NoOp verifies repeated
// refunds are idempotent even when the second delivery uses a distinct
// provider_payment_id (e.g. the client re-triggered the refund endpoint) —
// the order-status guard, not literal event replay, is what protects
// ticket_stock from being decremented twice.
func TestRecordWebhookEvent_DoubleRefund_DistinctEvents_NoOp(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := paidOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	_, transitioned1, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_refund_first",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusRefunded,
	})
	if err != nil {
		t.Fatalf("first RecordWebhookEvent (refund): %v", err)
	}
	if !transitioned1 {
		t.Fatal("expected first refund event to transition the order")
	}

	recorded2, transitioned2, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_refund_second",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusRefunded,
	})
	if err != nil {
		t.Fatalf("second RecordWebhookEvent (refund): %v", err)
	}
	if !recorded2 {
		t.Error("expected recorded=true (this is a fresh provider_payment_id, not a literal replay)")
	}
	if transitioned2 {
		t.Error("expected transitioned=false — order already refunded")
	}

	var orderStatus, reservationStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)
	if orderStatus != "refunded" {
		t.Errorf("expected order to stay refunded, got %q", orderStatus)
	}
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)
	if reservationStatus != "cancelled" {
		t.Errorf("expected reservation to stay cancelled, got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 0 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=0 active_reservations=0 (not double-decremented), got %d/%d", confirmedQty, activeRes)
	}
}

// TestConcurrentRecordWebhookEvent_SameEvent is the R-11 acceptance
// criterion: 100 concurrent deliveries of the same webhook event must result
// in exactly 1 payments row and exactly 1 order transition.
func TestConcurrentRecordWebhookEvent_SameEvent(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	event := repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_concurrent",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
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

// TestConcurrentRecordWebhookEvent_SameRefundEvent mirrors
// TestConcurrentRecordWebhookEvent_SameEvent for the refund path: 100
// concurrent deliveries of the identical refund event must result in
// exactly 1 payments row and exactly 1 order transition.
func TestConcurrentRecordWebhookEvent_SameRefundEvent(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := paidOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	event := repository.WebhookEvent{
		OrderID: orderID, Provider: "mock", ProviderPaymentID: "pi_test_refund_concurrent",
		AmountCents: amountCents, PaymentStatus: repository.PaymentStatusRefunded,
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
	testDB.QueryRow("SELECT COUNT(*) FROM payments WHERE provider_payment_id = $1", "pi_test_refund_concurrent").Scan(&count)
	if count != 1 {
		t.Errorf("expected exactly 1 payments row, got %d", count)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 0 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=0 active_reservations=0, got %d/%d", confirmedQty, activeRes)
	}
}

// TestConcurrentRefund_DistinctEvents_SameOrder_NoCorruption races N
// concurrent refund attempts, each with a distinct provider_payment_id (as
// if a client hammered the refund-initiation endpoint), against the same
// paid order. Exactly one must win; ticket_stock must never go negative or
// be decremented twice. Unlike
// TestConcurrentFailedAndSucceeded_SameOrder_NoCorruption, ErrOrderAlreadyResolved
// is NOT expected here — every concurrent attempt is serialized at the
// reservation-row lock before any of them could reach the final orders guard
// (see recordRefundedPayment's doc comment), so any occurrence here is a
// regression signal, not accepted noise.
func TestConcurrentRefund_DistinctEvents_SameOrder_NoCorruption(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := paidOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	const goroutines = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	var transitionedCount int
	var errs []error

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, transitioned, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
				OrderID: orderID, Provider: "mock", ProviderPaymentID: fmt.Sprintf("pi_refund_race_%d", i),
				AmountCents: amountCents, PaymentStatus: repository.PaymentStatusRefunded,
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			}
			if transitioned {
				transitionedCount++
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		t.Errorf("call %d: unexpected error (ErrOrderAlreadyResolved should be structurally unreachable here): %v", i, err)
	}
	if transitionedCount != 1 {
		t.Errorf("expected exactly 1 call to transition the order, got %d", transitionedCount)
	}

	var orderStatus, reservationStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)
	if orderStatus != "refunded" {
		t.Errorf("expected order status refunded, got %q", orderStatus)
	}
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)
	if reservationStatus != "cancelled" {
		t.Errorf("expected reservation status cancelled, got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty != 0 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=0 active_reservations=0 (not decremented twice), got %d/%d", confirmedQty, activeRes)
	}
}

// TestConcurrentExpireAndWebhookSucceeded_NoCorruption is the core R-12
// acceptance test: races the batch expiration worker against a payment
// succeeding at the same moment, on the same reservation. Proves the
// forbidden state (order paid while its stock was already released, or vice
// versa) is structurally impossible, not just unlikely. See Decision 24.
func TestConcurrentExpireAndWebhookSucceeded_NoCorruption(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	resRepo := newRepo()
	payRepo := newPaymentRepo()
	ctx := context.Background()

	// quantity=3 (not 1): proves the race resolves consistently for the
	// stock-quantity case too, not just the historical single-ticket shape.
	resID, err := resRepo.CreateReservation(ctx, activityID, activityIDTier, userID, 30*time.Second, 3)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	checkout, err := resRepo.Checkout(ctx, resID, userID, 5*time.Minute, time.Hour, nil)
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	orderID, amountCents := checkout.OrderID, checkout.AmountCents

	// Force the payment window to already have lapsed, so the reservation is
	// immediately eligible for ExpireReservationsBatch, while the webhook side
	// races to confirm it via the still-pending_payment order.
	if _, err := testDB.Exec("UPDATE reservations SET expires_at = now() - interval '1 second' WHERE id = $1", resID); err != nil {
		t.Fatalf("force expiry: %v", err)
	}

	const goroutinesPerSide = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error

	for i := 0; i < goroutinesPerSide; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := resRepo.ExpireReservationsBatch(ctx, 1, nil); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
		go func(i int) {
			defer wg.Done()
			_, _, err := payRepo.RecordWebhookEvent(ctx, repository.WebhookEvent{
				OrderID:           orderID,
				Provider:          "mock",
				ProviderPaymentID: fmt.Sprintf("pi_race_%d", i),
				AmountCents:       amountCents,
				PaymentStatus:     repository.PaymentStatusSucceeded,
			})
			// Distinct payment ids means these are distinct charges, and
			// idx_payments_order_succeeded now permits one per order, so all but
			// the winner are rejected. Expected, not noise: before the index
			// they were silent no-ops (the order had already left
			// pending_payment), so the race being exercised is unchanged — only
			// the rejection is now explicit instead of invisible.
			if err != nil && !errors.Is(err, appErr.ErrDuplicateSucceededPayment) {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		t.Errorf("call %d: unexpected error: %v", i, err)
	}

	assertAtMostOneSucceededPayment(t, orderID)

	var reservationStatus, orderStatus string
	testDB.QueryRow("SELECT status FROM reservations WHERE id = $1", resID).Scan(&reservationStatus)
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)

	if reservationStatus != "confirmed" && reservationStatus != "expired" {
		t.Fatalf("reservation must reach a terminal state, got %q", reservationStatus)
	}
	if orderStatus != "paid" && orderStatus != "expired" {
		t.Fatalf("order must reach a terminal state, got %q", orderStatus)
	}

	// The forbidden state: the two must always agree on who won.
	if reservationStatus == "confirmed" && orderStatus != "paid" {
		t.Errorf("CORRUPTION: reservation confirmed but order is %q, not paid", orderStatus)
	}
	if reservationStatus == "expired" && orderStatus != "expired" {
		t.Errorf("CORRUPTION: reservation expired but order is %q, not expired", orderStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)
	if confirmedQty+activeRes > 10 {
		t.Errorf("stock invariant violated: confirmed=%d active=%d total=10", confirmedQty, activeRes)
	}
	switch reservationStatus {
	case "confirmed":
		if confirmedQty != 3 || activeRes != 0 {
			t.Errorf("expected confirmed_quantity=3 active_reservations=0 for the paid outcome, got %d/%d", confirmedQty, activeRes)
		}
	case "expired":
		if confirmedQty != 0 || activeRes != 0 {
			t.Errorf("expected confirmed_quantity=0 active_reservations=0 for the expired outcome, got %d/%d", confirmedQty, activeRes)
		}
	}
}

// TestConcurrentFailedAndSucceeded_SameOrder_NoCorruption races a failed and a
// succeeded webhook event for the same order (distinct payment attempts).
// Exactly one of paid/payment_failed must win, and the reservation/stock must
// be consistent with whichever did. Exercises the ErrOrderAlreadyResolved
// rollback path under real concurrency. See Decision 24.
func TestConcurrentFailedAndSucceeded_SameOrder_NoCorruption(t *testing.T) {
	truncateAll(t)
	activityID, activityIDTier := insertActivity(t, 10)
	userID := insertUser(t)
	orderID, amountCents := checkoutOrder(t, activityID, activityIDTier, userID)
	repo := newPaymentRepo()
	ctx := context.Background()

	const goroutinesPerSide = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error

	// ErrOrderAlreadyResolved is an expected outcome here, not corruption: it's
	// the defense-in-depth rollback firing when a succeeded and a failed
	// attempt both pass their own precondition read before either commits
	// (Decision 24). In production this maps to a 500 and the provider
	// redelivers; the redelivery then cleanly no-ops. Any other error is not
	// expected.
	for i := 0; i < goroutinesPerSide; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			_, _, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
				OrderID: orderID, Provider: "mock", ProviderPaymentID: fmt.Sprintf("pi_fail_%d", i),
				AmountCents: amountCents, PaymentStatus: repository.PaymentStatusFailed,
			})
			if err != nil && !errors.Is(err, appErr.ErrOrderAlreadyResolved) {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			_, _, err := repo.RecordWebhookEvent(ctx, repository.WebhookEvent{
				OrderID: orderID, Provider: "mock", ProviderPaymentID: fmt.Sprintf("pi_succeed_%d", i),
				AmountCents: amountCents, PaymentStatus: repository.PaymentStatusSucceeded,
			})
			// ErrDuplicateSucceededPayment joins ErrOrderAlreadyResolved as an
			// expected outcome: these are ten distinct charges against one
			// order, and idx_payments_order_succeeded admits exactly one. The
			// count assertion after the wait is what pins that.
			if err != nil && !errors.Is(err, appErr.ErrOrderAlreadyResolved) &&
				!errors.Is(err, appErr.ErrDuplicateSucceededPayment) {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		t.Errorf("call %d: unexpected error: %v", i, err)
	}

	assertAtMostOneSucceededPayment(t, orderID)

	var orderStatus, reservationStatus string
	testDB.QueryRow("SELECT status FROM orders WHERE id = $1", orderID).Scan(&orderStatus)
	testDB.QueryRow("SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", orderID).Scan(&reservationStatus)

	if orderStatus != "paid" && orderStatus != "payment_failed" {
		t.Fatalf("order must land on paid or payment_failed, got %q", orderStatus)
	}

	var confirmedQty, activeRes int
	testDB.QueryRow("SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID).Scan(&confirmedQty, &activeRes)

	switch orderStatus {
	case "paid":
		if reservationStatus != "confirmed" {
			t.Errorf("CORRUPTION: order paid but reservation is %q, not confirmed", reservationStatus)
		}
		if confirmedQty != 1 || activeRes != 0 {
			t.Errorf("expected confirmed_quantity=1 active_reservations=0, got %d/%d", confirmedQty, activeRes)
		}
	case "payment_failed":
		if reservationStatus != "active" {
			t.Errorf("CORRUPTION: order payment_failed but reservation is %q, not active", reservationStatus)
		}
		if confirmedQty != 0 || activeRes != 1 {
			t.Errorf("expected confirmed_quantity=0 active_reservations=1 (untouched), got %d/%d", confirmedQty, activeRes)
		}
	}
}
