package errors

import "errors"

var (
	ErrQueueFull               = errors.New("queue full")
	ErrSoldOut                 = errors.New("sold out")
	ErrRetryExceed             = errors.New("retry attempts exceeded")
	ErrQueueClosed             = errors.New("queue closed")
	ErrQueueTimeout            = errors.New("queue wait timeout")
	ErrReservationExpired      = errors.New("reservation expired")
	ErrActiveReservationsDrift = errors.New("active reservations drift detected during batch expire")
	ErrActivityNotFound        = errors.New("activity not found")
)
