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

	// IdempotencyKey must be stable across every CreatePayment call for the
	// same order, and distinct between orders. Checkout is idempotent on the
	// order itself (orders.reservation_id is UNIQUE), but the provider call
	// that follows is not: without a key, a repeat checkout mints a second
	// payable intent for one order and the user can be charged twice. Real
	// gateways dedupe on this — Stripe's Idempotency-Key header is the model —
	// so an adapter should forward it rather than invent its own.
	//
	// Deliberately not the client-supplied Idempotency-Key header: that one is
	// optional and caller-controlled, while this must exist and must be
	// derived from the order.
	IdempotencyKey string
}

// PaymentIntent is the provider's handle for an in-progress payment. Status
// is a free-form, provider-defined string (not standardized across adapters,
// since Stripe/綠界/藍新 all use different vocabularies) — only the webhook
// Event's Type needs a normalized value the application's own state machine
// reacts to.
type PaymentIntent struct {
	ID          string
	Status      string
	AmountCents int64
	Currency    string
}

// Event is a normalized webhook event delivered asynchronously by the
// provider. OrderID/AmountCents are included because, on the first delivery
// of an event, there is no existing payments row yet to look up
// provider_payment_id -> order_id from — the payload must self-describe both.
type Event struct {
	ID          string
	Type        string
	PaymentID   string
	OrderID     int64
	AmountCents int64
}

// Event type constants, named after their real Stripe equivalents (this
// port's design premise is Stripe-shaped; see Decision 22).
const (
	EventTypePaymentSucceeded = "payment_intent.succeeded"
	EventTypePaymentFailed    = "payment_intent.payment_failed"
	EventTypeChargeRefunded   = "charge.refunded"
)

// Provider is the payment gateway port. CreatePayment and VerifyWebhook are
// wired up to real callers; Refund completes the Stripe-shaped contract the
// roadmap asks for up front so a real adapter — and the future refund flow
// that consumes it — can land without touching this interface.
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
