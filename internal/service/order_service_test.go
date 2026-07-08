package service

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
)

// ── Mock types ────────────────────────────────────────────────────────────────

type mockOrderRepo struct {
	refundable *repository.RefundableOrder
	err        error
}

func (m *mockOrderRepo) GetRefundableOrder(_ context.Context, _ int64, _ uuid.UUID) (*repository.RefundableOrder, error) {
	return m.refundable, m.err
}

// mockRefundProvider is the fixed-field-style test double for refundProvider.
type mockRefundProvider struct {
	calledWith string
	err        error
}

func (m *mockRefundProvider) Refund(_ context.Context, paymentID string) error {
	m.calledWith = paymentID
	return m.err
}

// ── Tests ─────────────────────────────────────────────────────────────────────

func TestOrderService_Refund_Success(t *testing.T) {
	repo := &mockOrderRepo{refundable: &repository.RefundableOrder{ProviderPaymentID: "pi_mock_123"}}
	provider := &mockRefundProvider{}

	err := NewOrderService(repo, provider).Refund(context.Background(), 42, uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if provider.calledWith != "pi_mock_123" {
		t.Errorf("expected provider to receive ProviderPaymentID %q, got %q", "pi_mock_123", provider.calledWith)
	}
}

func TestOrderService_Refund_RepoError(t *testing.T) {
	for _, repoErr := range []error{appErr.ErrOrderNotFound, appErr.ErrForbidden, appErr.ErrOrderNotRefundable} {
		repo := &mockOrderRepo{err: repoErr}
		provider := &mockRefundProvider{}

		err := NewOrderService(repo, provider).Refund(context.Background(), 42, uuid.New())
		if !errors.Is(err, repoErr) {
			t.Errorf("expected %v, got %v", repoErr, err)
		}
		if provider.calledWith != "" {
			t.Errorf("expected provider to never be called when repo returns %v", repoErr)
		}
	}
}

func TestOrderService_Refund_ProviderError(t *testing.T) {
	repo := &mockOrderRepo{refundable: &repository.RefundableOrder{ProviderPaymentID: "pi_mock_123"}}
	provider := &mockRefundProvider{err: errors.New("gateway down")}

	err := NewOrderService(repo, provider).Refund(context.Background(), 42, uuid.New())
	if !errors.Is(err, appErr.ErrPaymentProviderUnavailable) {
		t.Errorf("expected ErrPaymentProviderUnavailable, got %v", err)
	}
}
