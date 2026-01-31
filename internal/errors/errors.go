package errors

import "errors"

var (
	ErrQueueFull   = errors.New("queue full")
	ErrSoldOut     = errors.New("sold out")
	ErrRetryExceed = errors.New("retry attempts exceeded")
	ErrQueueClosed = errors.New("queue closed")
)
