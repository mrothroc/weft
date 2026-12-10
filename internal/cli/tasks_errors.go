package cli

// Domain-typed helpers retained after the pluginproxy migration. They map
// neutral apperrors sentinels (and HTTP status patterns for cloud plugin
// responses) to navigational CLI errors while the command parents are owned by
// plugin manifests.

import (
	"errors"
	"fmt"

	"wefthq.dev/weft/core/apperrors"
)

// handleTaskError maps domain errors to navigational errors for tasks.
// Checks both typed errors (local storage) and HTTP status patterns
// (cloud plugin responses).
func handleTaskError(err error, id string) error {
	if errors.Is(err, apperrors.ErrNotFound) || containsHTTPStatus(err, "404") {
		return NotFoundErr("task", id, "weft tasks list")
	}
	if errors.Is(err, apperrors.ErrInvalid) || containsHTTPStatus(err, "400") {
		return WrapWithSuggestion(fmt.Errorf("invalid input: %w", err), "weft tasks create --help")
	}
	if errors.Is(err, apperrors.ErrConflict) || containsHTTPStatus(err, "409") {
		return WrapWithSuggestion(fmt.Errorf("conflict: %w", err), "weft tasks get "+id)
	}
	if errors.Is(err, apperrors.ErrForbidden) || containsHTTPStatus(err, "401") || containsHTTPStatus(err, "403") {
		return WrapWithSuggestion(fmt.Errorf("forbidden: %w", err), "weft auth login")
	}
	return err
}
