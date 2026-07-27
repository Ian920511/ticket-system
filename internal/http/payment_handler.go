package http

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"

	appErr "ticket-system/internal/errors"
	appmetrics "ticket-system/internal/metrics"
	"ticket-system/internal/payment"
	"ticket-system/internal/repository"
)

// webhookSignatureHeader is this endpoint's own property, not the current
// adapter's — the Provider port is designed for non-Stripe adapters later
// (綠界/藍新 don't even use a signature header), so this generic endpoint
// deliberately does not hardcode Stripe's "Stripe-Signature" name.
const webhookSignatureHeader = "X-Webhook-Signature"

// paymentProviderVerifier is the subset of payment.Provider used by PaymentHandler.
type paymentProviderVerifier interface {
	VerifyWebhook(payload []byte, signature string) (payment.Event, error)
}

// paymentRepository is the subset of repository.PaymentRepo used by PaymentHandler.
type paymentRepository interface {
	RecordWebhookEvent(ctx context.Context, event repository.WebhookEvent) (recorded, transitioned bool, err error)
}

type PaymentHandler struct {
	provider     paymentProviderVerifier
	repo         paymentRepository
	providerName string
	logger       *slog.Logger
}

func NewPaymentHandler(provider paymentProviderVerifier, repo paymentRepository, providerName string, logger *slog.Logger) *PaymentHandler {
	return &PaymentHandler{
		provider:     provider,
		repo:         repo,
		providerName: providerName,
		logger:       logger.With("handler", "payment"),
	}
}

// eventTypeToPaymentStatus maps a provider's Stripe-shaped event type string
// to this system's normalized payment outcome vocabulary. An unrecognized
// type is not an error — providers deliver many event types a given
// integration doesn't act on.
func eventTypeToPaymentStatus(eventType string) (status string, ok bool) {
	switch eventType {
	case payment.EventTypePaymentSucceeded:
		return repository.PaymentStatusSucceeded, true
	case payment.EventTypePaymentFailed:
		return repository.PaymentStatusFailed, true
	case payment.EventTypeChargeRefunded:
		return repository.PaymentStatusRefunded, true
	default:
		return "", false
	}
}

// Webhook receives payment provider callbacks. Idempotent: redelivering the
// same event is always safe (see PaymentRepo.RecordWebhookEvent).
//
//	@Summary		Payment webhook
//	@Description	Receives payment provider callbacks (payment succeeded/failed, refund). Verifies the signature; idempotent on provider_payment_id.
//	@Tags			payments
//	@Accept			json
//	@Param			X-Webhook-Signature	header	string	true	"HMAC-SHA256 signature over the raw request body"
//	@Success		200	"OK — event processed, replayed, or acknowledged as unhandled"
//	@Failure		400	{object}	ErrorResponse	"Invalid signature or malformed body"
//	@Failure		413	{object}	ErrorResponse	"Request body too large"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/payments/webhook [post]
func (h *PaymentHandler) Webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeError(w, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			writeError(w, "invalid request body", http.StatusBadRequest)
		}
		return
	}

	event, err := h.provider.VerifyWebhook(body, r.Header.Get(webhookSignatureHeader))
	if err != nil {
		appmetrics.WebhookEventsTotal.WithLabelValues("invalid_signature").Inc()
		h.logger.WarnContext(r.Context(), "webhook signature verification failed", "error", err)
		writeError(w, "invalid signature", http.StatusBadRequest)
		return
	}

	status, ok := eventTypeToPaymentStatus(event.Type)
	if !ok {
		appmetrics.WebhookEventsTotal.WithLabelValues("unknown_event_type").Inc()
		// Ack unhandled event types so the provider stops retrying.
		w.WriteHeader(http.StatusOK)
		return
	}

	recorded, transitioned, err := h.repo.RecordWebhookEvent(r.Context(), repository.WebhookEvent{
		OrderID:           event.OrderID,
		Provider:          h.providerName,
		ProviderPaymentID: event.PaymentID,
		AmountCents:       event.AmountCents,
		PaymentStatus:     status,
	})
	if err != nil {
		// Fail closed on money. A signature proves the event's origin, not that
		// its amount agrees with what was ordered, so a mismatch is rejected
		// rather than acked: 4xx surfaces it as a failed delivery on the
		// provider's side instead of leaving the discrepancy visible only in our
		// logs. The cost is an order the provider considers settled sitting
		// unpaid here until someone looks — which is the intended outcome, not a
		// side effect.
		// A second, different payment succeeded for an order that already has
		// one: the payload is well-formed and correctly signed, it just
		// conflicts with state we already hold — 409 rather than 400. Like the
		// amount mismatch this fails closed, because the money has already
		// moved and only provider-side reconciliation can put it back.
		if errors.Is(err, appErr.ErrDuplicateSucceededPayment) {
			appmetrics.WebhookEventsTotal.WithLabelValues("duplicate_payment").Inc()
			h.logger.ErrorContext(r.Context(), "order already has a succeeded payment — rejected, no state change",
				"order_id", event.OrderID, "payment_id", event.PaymentID, "error", err)
			writeError(w, "order already has a succeeded payment", http.StatusConflict)
			return
		}
		if errors.Is(err, appErr.ErrPaymentAmountMismatch) {
			appmetrics.WebhookEventsTotal.WithLabelValues("amount_mismatch").Inc()
			h.logger.ErrorContext(r.Context(), "webhook amount does not match order — rejected, no state change",
				"order_id", event.OrderID, "event_amount_cents", event.AmountCents, "error", err)
			writeError(w, "amount does not match order", http.StatusBadRequest)
			return
		}
		appmetrics.WebhookEventsTotal.WithLabelValues("error").Inc()
		h.logger.ErrorContext(r.Context(), "record webhook event failed", "order_id", event.OrderID, "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	switch {
	case !recorded:
		appmetrics.WebhookEventsTotal.WithLabelValues("replay").Inc()
	case transitioned:
		appmetrics.WebhookEventsTotal.WithLabelValues("success").Inc()
	default:
		// Out-of-order event (its precondition status wasn't met) — see
		// docs/decisions.md Decision 23.
		appmetrics.WebhookEventsTotal.WithLabelValues("no_op").Inc()
	}
	w.WriteHeader(http.StatusOK)
}
