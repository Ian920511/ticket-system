package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
	"ticket-system/internal/repository"
)

// orderRepository is the subset of repository.OrderRepo used by OrderService.
type orderRepository interface {
	GetRefundableOrder(ctx context.Context, orderID int64, userID uuid.UUID) (*repository.RefundableOrder, error)
}

// refundProvider is the subset of payment.Provider used by OrderService.
// Named distinctly from reservation_service.go's paymentProvider interface
// (same package — a duplicate type name would not compile).
type refundProvider interface {
	Refund(ctx context.Context, paymentID string) error
}

type OrderService struct {
	orderRepo       orderRepository
	paymentProvider refundProvider
}

func NewOrderService(orderRepo orderRepository, paymentProvider refundProvider) *OrderService {
	return &OrderService{orderRepo: orderRepo, paymentProvider: paymentProvider}
}

// Refund validates ownership/refundability, then asks the payment provider
// to reverse the charge — strictly outside any DB transaction (CLAUDE.md).
// Unlike Checkout there is no intermediate DB row to write first (no
// 'pending_refund' order status exists); the actual orders/reservations/
// ticket_stock transition happens later, atomically, when the provider's
// refund webhook is delivered (PaymentRepo.recordRefundedPayment).
func (s *OrderService) Refund(ctx context.Context, orderID int64, userID uuid.UUID) error {
	ctx, span := serviceTracer.Start(ctx, "OrderService.Refund",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.Int64("order.id", orderID),
			attribute.String("user.id", userID.String()),
		),
	)
	defer span.End()

	order, err := s.orderRepo.GetRefundableOrder(ctx, orderID, userID)
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrOrderNotFound):
			metrics.RefundTotal.WithLabelValues("not_found").Inc()
		case errors.Is(err, appErr.ErrForbidden):
			metrics.RefundTotal.WithLabelValues("forbidden").Inc()
		case errors.Is(err, appErr.ErrOrderNotRefundable):
			metrics.RefundTotal.WithLabelValues("not_refundable").Inc()
		default:
			metrics.RefundTotal.WithLabelValues("error").Inc()
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	if err := s.paymentProvider.Refund(ctx, order.ProviderPaymentID); err != nil {
		metrics.RefundTotal.WithLabelValues("provider_error").Inc()
		wrapped := fmt.Errorf("%w: %v", appErr.ErrPaymentProviderUnavailable, err)
		span.RecordError(wrapped)
		span.SetStatus(codes.Error, wrapped.Error())
		return wrapped
	}

	metrics.RefundTotal.WithLabelValues("success").Inc()
	return nil
}
