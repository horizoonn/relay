package processing

import "errors"

var (
	ErrInvalidRequest       = errors.New("invalid processing request")
	ErrIdempotencyKeyReused = errors.New("processing idempotency key reused")
	ErrNotSupported         = errors.New("processing not supported")
	ErrNotInitialized       = errors.New("processing not initialized")
	ErrRetryNotAllowed      = errors.New("processing retry not allowed")
)
