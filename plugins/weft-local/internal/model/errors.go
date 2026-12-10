package model

import (
	"wefthq.dev/weft/core/apperrors"
)

var (
	// ErrNotFound indicates the requested entity does not exist.
	ErrNotFound = apperrors.ErrNotFound

	// ErrConflict indicates a conflicting operation (e.g., duplicate ID).
	ErrConflict = apperrors.ErrConflict

	// ErrInvalid indicates invalid input data.
	ErrInvalid = apperrors.ErrInvalid

	// ErrUnauthorized indicates authentication is required or insufficient.
	ErrUnauthorized = apperrors.ErrUnauthorized

	// ErrServiceUnavailable indicates a required runtime service is not configured.
	ErrServiceUnavailable = apperrors.ErrServiceUnavailable

	// ErrForbidden indicates the caller does not have permission for this operation.
	ErrForbidden = apperrors.ErrForbidden

	// ErrQueued indicates the operation was queued for later replay because
	// the backend was unreachable. Callers can check for this error to
	// inform the user that the write will be applied when connectivity
	// is restored.
	ErrQueued = apperrors.ErrQueued
)
