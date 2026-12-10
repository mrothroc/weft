package executor

import (
	"errors"
	"wefthq.dev/weft/core/apperrors"
)

// checkpointAbsentOnly recognizes idempotent absence without hiding another
// failure joined with it, or a reporting/recovery classification wrapping it.
func checkpointAbsentOnly(err error) bool {
	var progress *ProgressReportError
	if recoveryOutcome(err) || errors.Is(err, ErrLeaseLost) || errors.As(err, &progress) {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !checkpointAbsentOnly(child) {
				return false
			}
		}
		return true
	}
	if wrapped := errors.Unwrap(err); wrapped != nil {
		return checkpointAbsentOnly(wrapped)
	}
	return err == apperrors.ErrNotFound
}
