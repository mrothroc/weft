package apperrors

import "errors"

var (
	// ErrNotFound indicates the requested entity does not exist.
	ErrNotFound = errors.New("not found")

	// ErrConflict indicates a conflicting operation.
	ErrConflict = errors.New("conflict")

	// ErrInvalid indicates invalid input data.
	ErrInvalid = errors.New("invalid")

	// ErrUnauthorized indicates authentication is required or insufficient.
	ErrUnauthorized = errors.New("unauthorized")

	// ErrServiceUnavailable indicates a required runtime service is not configured.
	ErrServiceUnavailable = errors.New("service unavailable")

	// ErrForbidden indicates the caller does not have permission for this operation.
	ErrForbidden = errors.New("forbidden")

	// ErrQueued indicates the operation was queued for later replay because the
	// backend was unreachable.
	ErrQueued = errors.New("operation queued (offline)")
)
