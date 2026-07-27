package payment_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"ticket-system/internal/payment"
)

const testWebhookSecret = "this-is-a-32-char-webhook-secret" //nolint:gosec // G101: test fixture, not a real credential

func sign(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

// TestMockProvider_CreatePayment_IdempotencyKey_SameIntent pins the property
// that stops one order from acquiring two payable intents.
//
// Checkout is idempotent on the order — orders.reservation_id is UNIQUE, so a
// repeat call returns the same order row — but the provider call afterwards ran
// unconditionally and minted a fresh intent every time. Two live intents means
// two payable handles for one order, so a user can be charged twice; the second
// succeeded webhook then no-ops the transition (Decision 24's guard holds, so
// stock stays correct) and leaves a second succeeded payments row that only
// provider-side reconciliation can resolve.
//
// The system's half of the contract is passing a key that is stable across
// retries for the same order; honouring it is the provider's. This asserts the
// mock honours it, which is what makes the end-to-end behaviour testable at all.
func TestMockProvider_CreatePayment_IdempotencyKey_SameIntent(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	order := payment.Order{OrderID: 42, AmountCents: 150000, Currency: "TWD", IdempotencyKey: "order-42"}

	first, err := p.CreatePayment(context.Background(), order)
	if err != nil {
		t.Fatalf("first CreatePayment: %v", err)
	}
	second, err := p.CreatePayment(context.Background(), order)
	if err != nil {
		t.Fatalf("second CreatePayment: %v", err)
	}

	if first.ID != second.ID {
		t.Errorf("same idempotency key produced two intents: %q then %q — one order is now payable twice",
			first.ID, second.ID)
	}

	// A different order must still get its own intent, or the key would be
	// collapsing unrelated payments into one.
	other := payment.Order{OrderID: 43, AmountCents: 150000, Currency: "TWD", IdempotencyKey: "order-43"}
	otherIntent, err := p.CreatePayment(context.Background(), other)
	if err != nil {
		t.Fatalf("CreatePayment for other order: %v", err)
	}
	if otherIntent.ID == first.ID {
		t.Errorf("distinct orders collapsed onto one intent %q", first.ID)
	}
}

// TestMockProvider_CreatePayment_NoIdempotencyKey_StaysDistinct keeps the
// absence of a key visible. Silently deduping without one would make a caller
// that forgot to pass it look correct here and fail against a real provider.
func TestMockProvider_CreatePayment_NoIdempotencyKey_StaysDistinct(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	order := payment.Order{OrderID: 42, AmountCents: 150000, Currency: "TWD"}

	first, err := p.CreatePayment(context.Background(), order)
	if err != nil {
		t.Fatalf("first CreatePayment: %v", err)
	}
	second, err := p.CreatePayment(context.Background(), order)
	if err != nil {
		t.Fatalf("second CreatePayment: %v", err)
	}
	if first.ID == second.ID {
		t.Errorf("no key supplied, yet the mock deduped anyway (%q) — a caller omitting the key would look correct here and fail against a real provider", first.ID)
	}
}

func TestMockProvider_CreatePayment_Success(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	order := payment.Order{OrderID: 42, AmountCents: 150000, Currency: "TWD"}

	intent, err := p.CreatePayment(context.Background(), order)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(intent.ID, "pi_mock_") {
		t.Errorf("expected ID prefixed with pi_mock_, got %q", intent.ID)
	}
	if intent.AmountCents != order.AmountCents {
		t.Errorf("expected AmountCents %d, got %d", order.AmountCents, intent.AmountCents)
	}
	if intent.Currency != order.Currency {
		t.Errorf("expected Currency %q, got %q", order.Currency, intent.Currency)
	}
	if intent.Status == "" {
		t.Error("expected non-empty Status")
	}
}

func TestMockProvider_CreatePayment_ConfiguredError(t *testing.T) {
	wantErr := errors.New("gateway down")
	p := &payment.MockProvider{Err: wantErr}

	_, err := p.CreatePayment(context.Background(), payment.Order{})
	if !errors.Is(err, wantErr) {
		t.Errorf("expected %v, got %v", wantErr, err)
	}
}

// TestMockProvider_CreatePayment_DelayHonorsContextCancellation proves the
// mock's delay is context-aware (a raw time.Sleep would ignore cancellation
// and always run to completion, which this test would catch as a timeout).
func TestMockProvider_CreatePayment_DelayHonorsContextCancellation(t *testing.T) {
	p := &payment.MockProvider{Delay: time.Hour}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := p.CreatePayment(ctx, payment.Order{})
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("CreatePayment took %v — did not honor context cancellation", elapsed)
	}
}

func TestMockProvider_VerifyWebhook_Success(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	payload := []byte(`{"id":"evt_1","type":"payment_intent.succeeded","payment_id":"pi_mock_1","order_id":42,"amount_cents":150000}`)
	sig := sign(testWebhookSecret, payload)

	event, err := p.VerifyWebhook(payload, sig)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if event.ID != "evt_1" || event.Type != "payment_intent.succeeded" || event.PaymentID != "pi_mock_1" {
		t.Errorf("unexpected event: %+v", event)
	}
	if event.OrderID != 42 || event.AmountCents != 150000 {
		t.Errorf("expected OrderID 42 / AmountCents 150000, got %+v", event)
	}
}

func TestMockProvider_VerifyWebhook_WrongSignature(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	payload := []byte(`{"id":"evt_1","type":"payment_intent.succeeded"}`)

	if _, err := p.VerifyWebhook(payload, "not-the-right-signature"); err == nil {
		t.Error("expected an error for a wrong signature")
	}
}

func TestMockProvider_VerifyWebhook_TamperedPayload(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	original := []byte(`{"id":"evt_1","type":"payment_intent.succeeded","amount_cents":100}`)
	sig := sign(testWebhookSecret, original)

	tampered := []byte(`{"id":"evt_1","type":"payment_intent.succeeded","amount_cents":999999}`)
	if _, err := p.VerifyWebhook(tampered, sig); err == nil {
		t.Error("expected an error when the payload doesn't match the signature")
	}
}

func TestMockProvider_VerifyWebhook_MalformedPayload(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	payload := []byte(`not-json`)
	sig := sign(testWebhookSecret, payload)

	if _, err := p.VerifyWebhook(payload, sig); err == nil {
		t.Error("expected an error for a signature-valid but malformed JSON payload")
	}
}

func TestMockProvider_Refund_Success(t *testing.T) {
	p := payment.NewMockProvider(testWebhookSecret)
	if err := p.Refund(context.Background(), "pi_mock_x"); err != nil {
		t.Errorf("expected no error, got %v", err)
	}
}

func TestMockProvider_Refund_ConfiguredError(t *testing.T) {
	wantErr := errors.New("gateway down")
	p := &payment.MockProvider{RefundErr: wantErr}

	err := p.Refund(context.Background(), "pi_mock_x")
	if !errors.Is(err, wantErr) {
		t.Errorf("expected %v, got %v", wantErr, err)
	}
}
