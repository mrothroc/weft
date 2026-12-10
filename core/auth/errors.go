// Package auth defines client-facing auth errors and wire error codes.
// Concrete auth implementations may reuse these values across package
// boundaries without importing runtime auth behavior from core.
package auth

import "errors"

// --- Sentinel Errors ---

// ErrNoBrowserAuth is returned when browser-based authentication is requested
// but an auth provider endpoint is not configured.
var ErrNoBrowserAuth = errors.New("browser authentication not available")

// --- Error Code Constants ---
// These error codes are machine-readable strings returned in ErrorResponse.
// The CLI uses them to determine appropriate retry or user-facing behavior.

const (
	// ErrInvalidRequest indicates a missing or malformed request body.
	ErrInvalidRequest = "invalid_request"

	// ErrInvalidToken indicates the provided token is invalid or expired.
	ErrInvalidToken = "invalid_token"

	// ErrInvalidGrant indicates the refresh token is invalid or revoked.
	ErrInvalidGrant = "invalid_grant"

	// ErrServerError indicates an internal server error during processing.
	ErrServerError = "server_error"
)
