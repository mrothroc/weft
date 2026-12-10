package entity

import (
	"errors"

	"wefthq.dev/weft/core/apperrors"
)

// Error sentinels for the entity contract. These are re-exports of the
// canonical sentinels defined in core/apperrors; callers can use
// errors.Is(err, entity.ErrNotFound) without taking a direct dependency
// on core/apperrors.
//
// Providers MUST wrap one of these sentinels in every returned error so
// callers can interpret the error class portably:
//
//	if errors.Is(err, entity.ErrNotFound) { ... }
//
// Adding a new error class here is a contract change. Keep it mapped to
// the canonical sentinel vocabulary in core/apperrors.
var (
	// ErrNotFound indicates the requested entity does not exist.
	ErrNotFound = apperrors.ErrNotFound

	// ErrConflict indicates a conflicting operation (e.g. OCC mismatch,
	// duplicate ID).
	ErrConflict = apperrors.ErrConflict

	// ErrInvalid indicates invalid input (missing required fields,
	// unknown field, bad enum value, wrong op for the field type).
	ErrInvalid = apperrors.ErrInvalid

	// ErrProviderUnavailable indicates the provider cannot serve the
	// requested operation because it is missing, disabled, offline, or
	// does not support the requested capability.
	//
	// ErrProviderUnavailable and ErrServiceUnavailable are deliberately
	// the SAME sentinel (both re-export apperrors.ErrServiceUnavailable),
	// so errors.Is treats them interchangeably. Both names are retained
	// as exported contract (audited 2026-06, R3 B4): ErrProviderUnavailable
	// is the canonical name on the Provider contract surface (provider.go,
	// lifecycle.go, validation.go, ErrorCodeFor/ErrorForCode), while
	// ErrServiceUnavailable is the broad service-class name used by
	// facades (e.g. internal/entityservice's narrow-vs-broad error
	// taxonomy) and external vendored consumers. Do not remove either
	// without a coordinated public-API deprecation.
	ErrProviderUnavailable = apperrors.ErrServiceUnavailable

	// ErrUnauthorized indicates authentication is required or
	// insufficient.
	ErrUnauthorized = apperrors.ErrUnauthorized

	// ErrServiceUnavailable indicates the operation is not supported by
	// this Provider for this Kind (advertised via Capabilities) or the
	// backing service is offline. Same sentinel as ErrProviderUnavailable —
	// see the retention note there.
	ErrServiceUnavailable = apperrors.ErrServiceUnavailable

	// ErrForbidden indicates the caller lacks permission for this
	// operation.
	ErrForbidden = apperrors.ErrForbidden

	// ErrQueued indicates the operation was queued for later replay
	// because the backend was unreachable.
	ErrQueued = apperrors.ErrQueued
)

// ErrorCode is the stable JSON error code used when an entity provider
// crosses a process boundary.
type ErrorCode string

const (
	ErrorCodeNotFound            ErrorCode = "not_found"
	ErrorCodeConflict            ErrorCode = "conflict"
	ErrorCodeInvalid             ErrorCode = "invalid"
	ErrorCodeUnauthorized        ErrorCode = "unauthorized"
	ErrorCodeForbidden           ErrorCode = "forbidden"
	ErrorCodeProviderUnavailable ErrorCode = "provider_unavailable"
)

// ErrorEnvelope is the JSON payload shape for provider errors.
type ErrorEnvelope struct {
	Code    ErrorCode      `json:"code"`
	Message string         `json:"message,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// ErrorCodeFor maps a Go error to the entity contract's stable JSON code.
func ErrorCodeFor(err error) (ErrorCode, bool) {
	switch {
	case err == nil:
		return "", false
	case errors.Is(err, ErrNotFound):
		return ErrorCodeNotFound, true
	case errors.Is(err, ErrConflict):
		return ErrorCodeConflict, true
	case errors.Is(err, ErrInvalid):
		return ErrorCodeInvalid, true
	case errors.Is(err, ErrUnauthorized):
		return ErrorCodeUnauthorized, true
	case errors.Is(err, ErrForbidden):
		return ErrorCodeForbidden, true
	case errors.Is(err, ErrProviderUnavailable), errors.Is(err, ErrServiceUnavailable):
		return ErrorCodeProviderUnavailable, true
	default:
		return "", false
	}
}

// ErrorForCode maps a JSON error code back to the corresponding sentinel.
func ErrorForCode(code ErrorCode) (error, bool) {
	switch code {
	case ErrorCodeNotFound:
		return ErrNotFound, true
	case ErrorCodeConflict:
		return ErrConflict, true
	case ErrorCodeInvalid:
		return ErrInvalid, true
	case ErrorCodeUnauthorized:
		return ErrUnauthorized, true
	case ErrorCodeForbidden:
		return ErrForbidden, true
	case ErrorCodeProviderUnavailable:
		return ErrProviderUnavailable, true
	default:
		return nil, false
	}
}
