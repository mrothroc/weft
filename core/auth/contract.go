package auth

import (
	"context"
	"errors"
	"io"
)

// TokenProvider provides an authentication token suitable for outbound requests.
// Implementations may return a cached token or refresh it before returning.
type TokenProvider interface {
	// GetValidToken returns a token that is currently valid for API use.
	GetValidToken(ctx context.Context) (string, error)
}

// SessionStore persists and retrieves the active authentication session.
// Implementations may use memory, files, keychains, or other storage backends.
type SessionStore interface {
	// Save persists the supplied session as the current session.
	Save(session *Session) error

	// Get returns the current session, or nil and no error when no session exists.
	Get() (*Session, error)

	// Clear removes any persisted session state.
	Clear() error
}

// SessionReader exposes the current authentication state.
type SessionReader interface {
	// GetSession returns the current session, refreshing it first when needed.
	GetSession(ctx context.Context) (*Session, error)

	// IsAuthenticated reports whether a currently valid session is available.
	IsAuthenticated() bool

	// HasSession reports whether any persisted session exists that may be refreshable.
	HasSession() bool

	// HasAnySession reports whether any persisted session exists, even if stale.
	HasAnySession() bool
}

// InteractiveClient exposes the user-facing authentication lifecycle.
type InteractiveClient interface {
	// Login runs the interactive browser-based login flow. A nil session and
	// nil error means setup succeeded but continuation was skipped after the
	// context ended, and output received that status. It does not mean authenticated.
	// Failure to report that status is a reporting error retaining setup evidence,
	// not a transport/context error; callers must not silently treat it as success.
	Login(ctx context.Context, output io.Writer) (*Session, error)

	// LoginWithToken creates a session from a raw token. When supplied, apiURL
	// is stamped onto the stored session for later refreshes.
	LoginWithToken(ctx context.Context, token string, apiURL ...string) (*Session, error)

	// Logout clears all persisted authentication state.
	Logout(ctx context.Context) error

	// HasBrowserAuth reports whether interactive browser authentication is available.
	HasBrowserAuth() bool
}

// Client is the full auth contract consumed outside the concrete session package.
type Client interface {
	TokenProvider
	SessionReader
	InteractiveClient
}

var (
	// ErrUnauthenticated reports that no usable authenticated session is available.
	ErrUnauthenticated = errors.New("unauthenticated")

	// ErrExpired reports that authentication state exists but is no longer valid.
	ErrExpired = errors.New("authentication expired")

	// ErrTenantNotFound reports that the requested tenant cannot be resolved.
	ErrTenantNotFound = errors.New("tenant not found")
)
