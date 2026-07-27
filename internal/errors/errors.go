package errors

import "errors"

var (
	ErrQueueFull                   = errors.New("queue full")
	ErrSoldOut                     = errors.New("sold out")
	ErrRetryExceed                 = errors.New("retry attempts exceeded")
	ErrQueueClosed                 = errors.New("queue closed")
	ErrQueueTimeout                = errors.New("queue wait timeout")
	ErrReservationExpired          = errors.New("reservation expired")
	ErrReservationNotFound         = errors.New("reservation not found")
	ErrReservationAlreadyConfirmed = errors.New("reservation already confirmed")
	ErrReservationCancelled        = errors.New("reservation already cancelled")
	ErrActiveReservationsDrift     = errors.New("active reservations drift detected")
	ErrActivityNotFound            = errors.New("activity not found")
	ErrActivityCapacityViolation   = errors.New("total_tickets cannot be less than confirmed + active reservations")
	ErrTierNotFound                = errors.New("ticket tier not found for this activity")
	ErrTierCapacityViolation       = errors.New("total_tickets cannot be less than confirmed + active reservations for this tier")

	ErrEmailTaken            = errors.New("email already taken")
	ErrInvalidCredentials    = errors.New("invalid credentials")
	ErrUserBanned            = errors.New("user is banned")
	ErrAlreadyPurchased      = errors.New("already purchased a ticket for this activity")
	ErrPurchaseLimitExceeded = errors.New("purchase would exceed the per-user ticket limit for this activity")
	ErrAlreadyInQueue        = errors.New("user already in queue")
	ErrForbidden             = errors.New("forbidden")
	ErrUserNotFound          = errors.New("user not found")
	ErrInternalError         = errors.New("internal error")

	ErrPaymentProviderUnavailable = errors.New("payment provider unavailable")
	ErrIdempotencyKeyConflict     = errors.New("idempotency key already used for a different order")
	ErrOrderAlreadyResolved       = errors.New("order already resolved by a concurrent event")
	ErrPaymentAmountMismatch      = errors.New("payment amount does not match the order")
	ErrDuplicateSucceededPayment  = errors.New("order already has a succeeded payment")

	ErrOrderNotFound          = errors.New("order not found")
	ErrOrderNotRefundable     = errors.New("order not refundable")
	ErrConfirmedQuantityDrift = errors.New("confirmed quantity drift detected")

	ErrRefreshTokenInvalid = errors.New("refresh token invalid")
	ErrRefreshTokenReused  = errors.New("refresh token reused")
)
