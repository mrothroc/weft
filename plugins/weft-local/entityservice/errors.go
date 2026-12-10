package entityservice

import (
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// translateError converts a weft-local model.Err* sentinel into the
// canonical core/apperrors sentinel that core/entity re-exports.
//
// The mapping table:
//
//   - model.ErrNotFound -> apperrors.ErrNotFound
//   - model.ErrConflict -> apperrors.ErrConflict
//   - model.ErrInvalid -> apperrors.ErrInvalid
//   - model.ErrForbidden -> apperrors.ErrForbidden
//   - model.ErrUnauthorized -> apperrors.ErrUnauthorized
//   - model.ErrQueued -> apperrors.ErrQueued
//
// The model and apperrors sentinels share their human-readable text
// (both packages use the same strings like "not found"). To avoid
// redundant messages such as "not found: not found", translateError
// strips the trailing ": <sentinel-text>" suffix that the wrapped
// model.Err* produced before re-wrapping with the canonical sentinel.
// The result is errors.Is-equivalent to wrapping the canonical sentinel
// directly while preserving any context the caller prepended.
//
// Errors that do not match any model sentinel are returned unchanged.
// nil is returned unchanged.
func translateError(err error) error {
	if err == nil {
		return nil
	}
	var addition *taskpolicy.ReleaseAdditionError
	if errors.As(err, &addition) {
		return err
	}
	switch {
	case errors.Is(err, model.ErrNotFound):
		return rewrap(err, model.ErrNotFound, apperrors.ErrNotFound)
	case errors.Is(err, model.ErrConflict):
		return rewrap(err, model.ErrConflict, apperrors.ErrConflict)
	case errors.Is(err, model.ErrInvalid):
		return rewrap(err, model.ErrInvalid, apperrors.ErrInvalid)
	case errors.Is(err, model.ErrForbidden):
		return rewrap(err, model.ErrForbidden, apperrors.ErrForbidden)
	case errors.Is(err, model.ErrUnauthorized):
		return rewrap(err, model.ErrUnauthorized, apperrors.ErrUnauthorized)
	case errors.Is(err, model.ErrQueued):
		return rewrap(err, model.ErrQueued, apperrors.ErrQueued)
	default:
		return err
	}
}

// rewrap strips the trailing ": <oldSentinel.Error()>" suffix (added by
// fmt.Errorf %w in the source layer) and re-wraps with newSentinel so
// the final message reads "ctx ctx: <sentinel>" exactly once.
func rewrap(err, oldSentinel, newSentinel error) error {
	msg := err.Error()
	suffix := ": " + oldSentinel.Error()
	if strings.HasSuffix(msg, suffix) {
		msg = strings.TrimSuffix(msg, suffix)
	} else if msg == oldSentinel.Error() {
		// The error IS the sentinel itself (no wrapping context).
		return newSentinel
	}
	return fmt.Errorf("%s: %w", msg, newSentinel)
}

// errInvalidf constructs an ErrInvalid-wrapping error with a formatted
// message. Used by adapters for input validation that the service layer
// would not otherwise check (e.g. malformed neutral payload before the
// typed struct is built).
func errInvalidf(format string, args ...any) error {
	return fmt.Errorf(format+": %w", append(args, apperrors.ErrInvalid)...)
}

// errConflictf constructs an ErrConflict-wrapping error with a formatted
// message. Used when the neutral adapter detects a version-token mismatch
// before dispatching into a typed service path.
func errConflictf(format string, args ...any) error {
	return fmt.Errorf(format+": %w", append(args, apperrors.ErrConflict)...)
}
