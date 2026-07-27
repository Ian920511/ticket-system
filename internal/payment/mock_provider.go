package payment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// MockProvider is the first (and, for now, only) Provider implementation.
// It never talks to a real payment gateway. Tests control its behavior via
// exported fields — this repo's established mock convention (see
// mockReservationRepo in internal/service) — not function fields.
type MockProvider struct {
	// WebhookSecret is the shared HMAC-SHA256 key VerifyWebhook checks
	// signatures against. Required at construction (unlike Err/Delay below,
	// this is must-have runtime config, not an optional test override).
	WebhookSecret string
	// Err, if set, is returned by CreatePayment instead of a successful intent.
	Err error
	// Delay, if positive, makes CreatePayment block for this long before
	// proceeding. Context-aware: a cancelled/deadline-exceeded ctx returns
	// ctx.Err() immediately rather than ignoring cancellation.
	Delay time.Duration
	// RefundErr, if set, is returned by Refund instead of a successful refund.
	RefundErr error
}

var _ Provider = (*MockProvider)(nil)

// NewMockProvider returns a MockProvider that succeeds immediately with no
// configured delay, verifying webhooks against webhookSecret. Set Err/Delay
// directly to exercise the other CreatePayment paths.
func NewMockProvider(webhookSecret string) *MockProvider {
	return &MockProvider{WebhookSecret: webhookSecret}
}

func (p *MockProvider) CreatePayment(ctx context.Context, order Order) (PaymentIntent, error) {
	if p.Delay > 0 {
		select {
		case <-time.After(p.Delay):
		case <-ctx.Done():
			return PaymentIntent{}, ctx.Err()
		}
	}
	if p.Err != nil {
		return PaymentIntent{}, p.Err
	}
	// Derive the intent ID from the idempotency key so repeat calls for one
	// order resolve to the same intent, the way a real gateway's
	// Idempotency-Key handling does. A real adapter forwards the key and lets
	// the provider deduplicate; deriving it locally is how a mock with no
	// server behind it reproduces the same observable contract.
	//
	// Hashed rather than interpolated so the key's own format cannot leak into
	// an identifier other systems will treat as opaque.
	//
	// No key means no idempotency, deliberately: silently deduping would let a
	// caller that forgot to supply one look correct here and be charged twice
	// against a real provider.
	suffix := uuid.NewString()
	if order.IdempotencyKey != "" {
		sum := sha256.Sum256([]byte(order.IdempotencyKey))
		suffix = hex.EncodeToString(sum[:16])
	}

	return PaymentIntent{
		ID:          "pi_mock_" + suffix,
		Status:      "pending",
		AmountCents: order.AmountCents,
		Currency:    order.Currency,
	}, nil
}

// VerifyWebhook checks payload against an HMAC-SHA256 signature computed
// with WebhookSecret (mirroring how Stripe's own Go SDK verifies webhooks),
// then decodes the payload into an Event. Verification always happens before
// parsing — unverified JSON is never trusted.
func (p *MockProvider) VerifyWebhook(payload []byte, signature string) (Event, error) {
	mac := hmac.New(sha256.New, []byte(p.WebhookSecret))
	mac.Write(payload)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(signature), []byte(expected)) {
		return Event{}, errors.New("mock provider: invalid webhook signature")
	}

	var wp struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		PaymentID   string `json:"payment_id"`
		OrderID     int64  `json:"order_id"`
		AmountCents int64  `json:"amount_cents"`
	}
	if err := json.Unmarshal(payload, &wp); err != nil {
		return Event{}, fmt.Errorf("mock provider: invalid webhook payload: %w", err)
	}
	return Event{
		ID:          wp.ID,
		Type:        wp.Type,
		PaymentID:   wp.PaymentID,
		OrderID:     wp.OrderID,
		AmountCents: wp.AmountCents,
	}, nil
}

func (p *MockProvider) Refund(_ context.Context, _ string) error {
	return p.RefundErr
}
