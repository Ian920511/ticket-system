package payment_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ticket-system/internal/payment"
)

func TestMockProvider_CreatePayment_Success(t *testing.T) {
	p := payment.NewMockProvider()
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

func TestMockProvider_VerifyWebhook_NotImplemented(t *testing.T) {
	p := payment.NewMockProvider()
	if _, err := p.VerifyWebhook(nil, ""); err == nil {
		t.Error("expected an error since VerifyWebhook is not implemented until R-11")
	}
}

func TestMockProvider_Refund_NotImplemented(t *testing.T) {
	p := payment.NewMockProvider()
	if err := p.Refund(context.Background(), "pi_mock_x"); err == nil {
		t.Error("expected an error since Refund is not implemented until R-13")
	}
}
