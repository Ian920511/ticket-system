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
