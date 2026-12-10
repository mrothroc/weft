// Session types for weft's browser authentication flow.
// Defines the Session struct representing a user's authenticated state.
package auth

import "time"

// ExpiryBuffer is the duration before actual token expiration at which
// the session is considered invalid. This prevents tokens from expiring
// mid-request.
const ExpiryBuffer = 60 * time.Second

// Session represents a user's authenticated state, including provider-issued
// tokens. It serializes to JSON for keyring or file-based storage.
//
// Cloud-plugin-specific fields (tenant_id, tenant_memberships) have been
// removed from this struct. The host does not need them; the cloud plugin
// resolves tenant identity from the IDToken JWT claims. Persisted sessions
// that contain these fields will still load without error — Go's JSON
// decoder silently ignores unknown keys.
type Session struct {
	IDToken      string    `json:"id_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`

	// ApiURL is the auth service endpoint that issued this session's tokens.
	// Persisted so that token refresh always hits the same server,
	// even if the startup-time API URL changes between restarts.
	ApiURL string `json:"api_url,omitempty"`
}

// IsValid returns true if the session's ID token is currently usable.
// For JWT tokens (ExpiresAt is set), the token must remain valid for at least
// ExpiryBuffer (60 seconds). For opaque tokens (ExpiresAt is zero), the token
// is always considered valid — opaque tokens do not expire client-side; the
// server validates them on each request.
func (s Session) IsValid() bool {
	return s.IsValidAt(time.Now())
}

// IsValidAt checks validity against a specific time, enabling deterministic
// testing without clock interfaces.
// For opaque tokens (zero ExpiresAt), returns true if an IDToken is present.
// For JWT tokens, returns true if the token won't expire within ExpiryBuffer.
func (s Session) IsValidAt(now time.Time) bool {
	if s.ExpiresAt.IsZero() {
		// Opaque token: no expiry means the token is server-validated.
		// Treat as valid as long as we have a token string.
		return s.IDToken != ""
	}
	return now.Add(ExpiryBuffer).Before(s.ExpiresAt)
}
