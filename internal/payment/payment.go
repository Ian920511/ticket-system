// Package payment defines the PaymentProvider port: an abstraction over
// external payment gateways (Stripe, 綠界, 藍新, ...). The shape mirrors
// Stripe's own model — a synchronously-created PaymentIntent plus
// asynchronous webhook Events — so that swapping the mock adapter for a
// real one later requires only a new adapter file, no interface changes.
package payment

import (
	"context"

	"github.com/google/uuid"
)

// Order is the minimal snapshot of an order a Provider needs to create a
// payment: enough to charge the right amount and to tag the payment with
// metadata a human can use to reconcile it against this system's own records.
type Order struct {
	OrderID       int64
	ReservationID uuid.UUID
	UserID        uuid.UUID
	AmountCents   int64
	Currency      string
}

// PaymentIntent is the provider's handle for an in-progress payment. Status
// is a free-form, provider-defined string (not standardized across adapters,
// since Stripe/綠界/藍新 all use different vocabularies) — only the webhook
// Event's Type (R-11) needs a normalized value the application's own state
// machine reacts to.
type PaymentIntent struct {
	ID          string
	Status      string
	AmountCents int64
	Currency    string
}

// Event is a normalized webhook event delivered asynchronously by the
// provider. Not consumed anywhere yet (R-11 owns the webhook handler); the
// shape here is what VerifyWebhook already commits the port to producing.
type Event struct {
	ID        string
	Type      string
	PaymentID string
}

// Provider is the payment gateway port. CreatePayment is the only method
// R-10 calls; VerifyWebhook and Refund complete the Stripe-shaped contract
// the roadmap asks for up front so a real adapter — and R-11/R-13, which
// consume them — can land without touching this interface.
type Provider interface {
	// CreatePayment registers a new payment intent for order with the
	// provider. Callers must invoke this strictly outside any database
	// transaction (CLAUDE.md: no external calls inside a tx).
	CreatePayment(ctx context.Context, order Order) (PaymentIntent, error)

	// VerifyWebhook validates a webhook request's signature and decodes it
	// into a normalized Event. Takes the raw body and signature header value
	// rather than *http.Request so adapters and tests can construct inputs
	// directly — this matches Stripe's own Go SDK shape (webhook.ConstructEvent).
	VerifyWebhook(payload []byte, signature string) (Event, error)

	// Refund reverses a previously-created payment. Callers must invoke this
	// strictly outside any database transaction.
	Refund(ctx context.Context, paymentID string) error
}
