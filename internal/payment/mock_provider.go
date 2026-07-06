package payment

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// MockProvider is the first (and, for now, only) Provider implementation.
// It never talks to a real payment gateway. Tests control its behavior via
// exported fields — this repo's established mock convention (see
// mockReservationRepo in internal/service) — not function fields.
type MockProvider struct {
	// Err, if set, is returned by CreatePayment instead of a successful intent.
	Err error
	// Delay, if positive, makes CreatePayment block for this long before
	// proceeding. Context-aware: a cancelled/deadline-exceeded ctx returns
	// ctx.Err() immediately rather than ignoring cancellation.
	Delay time.Duration
}

var _ Provider = (*MockProvider)(nil)

// NewMockProvider returns a MockProvider that succeeds immediately with no
// configured delay. Set Err/Delay directly to exercise the other paths.
func NewMockProvider() *MockProvider {
	return &MockProvider{}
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
	return PaymentIntent{
		ID:          "pi_mock_" + uuid.NewString(),
		Status:      "pending",
		AmountCents: order.AmountCents,
		Currency:    order.Currency,
	}, nil
}

func (p *MockProvider) VerifyWebhook(_ []byte, _ string) (Event, error) {
	return Event{}, errors.New("mock provider: VerifyWebhook not implemented (R-11)")
}

func (p *MockProvider) Refund(_ context.Context, _ string) error {
	return errors.New("mock provider: Refund not implemented (R-13)")
}
