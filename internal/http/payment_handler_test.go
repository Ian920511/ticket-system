package http_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	appErr "ticket-system/internal/errors"
	apphttp "ticket-system/internal/http"
	"ticket-system/internal/payment"
	"ticket-system/internal/repository"
)

// mockPaymentProviderVerifier is the fixed-field-style test double for the
// handler's paymentProviderVerifier dependency.
type mockPaymentProviderVerifier struct {
	event payment.Event
	err   error
}

func (m *mockPaymentProviderVerifier) VerifyWebhook(_ []byte, _ string) (payment.Event, error) {
	return m.event, m.err
}

// mockPaymentRepository is the fixed-field-style test double for the
// handler's paymentRepository dependency.
type mockPaymentRepository struct {
	recorded     bool
	transitioned bool
	err          error
}

func (m *mockPaymentRepository) RecordWebhookEvent(_ context.Context, _ repository.WebhookEvent) (recorded, transitioned bool, err error) {
	return m.recorded, m.transitioned, m.err
}

func postWebhook(t *testing.T, body string, provider *mockPaymentProviderVerifier, repo *mockPaymentRepository) *httptest.ResponseRecorder {
	t.Helper()
	handler := apphttp.NewPaymentHandler(provider, repo, "mock", noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/payments/webhook", bytes.NewBufferString(body))
	rr := httptest.NewRecorder()
	handler.Webhook(rr, req)
	return rr
}

func TestWebhook_Success(t *testing.T) {
	provider := &mockPaymentProviderVerifier{event: payment.Event{
		Type: payment.EventTypePaymentSucceeded, PaymentID: "pi_1", OrderID: 1, AmountCents: 100,
	}}
	repo := &mockPaymentRepository{recorded: true, transitioned: true}

	rr := postWebhook(t, `{}`, provider, repo)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

// TestWebhook_AmountMismatch_Rejected pins the status code, because it is the
// whole point of the check: a 200 would tell the provider the event was
// accepted and leave the money discrepancy visible only in our own logs.
// 400 makes it a failed delivery on their side too.
func TestWebhook_AmountMismatch_Rejected(t *testing.T) {
	provider := &mockPaymentProviderVerifier{event: payment.Event{
		Type: payment.EventTypePaymentSucceeded, PaymentID: "pi_1", OrderID: 1, AmountCents: 99,
	}}
	repo := &mockPaymentRepository{err: appErr.ErrPaymentAmountMismatch}

	rr := postWebhook(t, `{}`, provider, repo)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for an amount that does not match the order, got %d", rr.Code)
	}
}

// TestWebhook_DuplicateSucceededPayment_Rejected pins 409 rather than 400: the
// payload is well-formed and correctly signed, it conflicts with state we
// already hold. Non-2xx either way, so the provider sees a failed delivery and
// the discrepancy is not left visible only in our logs.
func TestWebhook_DuplicateSucceededPayment_Rejected(t *testing.T) {
	provider := &mockPaymentProviderVerifier{event: payment.Event{
		Type: payment.EventTypePaymentSucceeded, PaymentID: "pi_second", OrderID: 1, AmountCents: 100,
	}}
	repo := &mockPaymentRepository{err: appErr.ErrDuplicateSucceededPayment}

	rr := postWebhook(t, `{}`, provider, repo)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409 for a second succeeded charge on one order, got %d", rr.Code)
	}
}

func TestWebhook_InvalidSignature(t *testing.T) {
	provider := &mockPaymentProviderVerifier{err: errors.New("invalid signature")}
	rr := postWebhook(t, `{}`, provider, &mockPaymentRepository{})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestWebhook_UnknownEventType(t *testing.T) {
	provider := &mockPaymentProviderVerifier{event: payment.Event{Type: "some.other.event"}}
	rr := postWebhook(t, `{}`, provider, &mockPaymentRepository{})
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 (ack unhandled event type), got %d", rr.Code)
	}
}

func TestWebhook_RepoError(t *testing.T) {
	provider := &mockPaymentProviderVerifier{event: payment.Event{Type: payment.EventTypePaymentSucceeded}}
	repo := &mockPaymentRepository{err: appErr.ErrInternalError}
	rr := postWebhook(t, `{}`, provider, repo)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestWebhook_BodyTooLarge(t *testing.T) {
	provider := &mockPaymentProviderVerifier{}
	handler := apphttp.NewPaymentHandler(provider, &mockPaymentRepository{}, "mock", noopLogger())
	req := httptest.NewRequest(http.MethodPost, "/payments/webhook", bytes.NewBufferString(`{"a":"b"}`))
	rr := httptest.NewRecorder()
	req.Body = http.MaxBytesReader(rr, req.Body, 1)
	handler.Webhook(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d", rr.Code)
	}
}
