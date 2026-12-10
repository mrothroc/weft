package auth

import (
	"encoding/json"
	"testing"
	"time"
)

// TestSessionUnmarshalLegacyTenantID verifies that sessions serialized before
// Session.TenantID was removed still unmarshal without error. Go's json.Unmarshal
// silently discards unknown keys, so old persisted sessions continue to load.
func TestSessionUnmarshalLegacyTenantID(t *testing.T) {
	t.Parallel()
	legacy := `{
		"id_token":      "tok-abc",
		"refresh_token": "rtok-abc",
		"expires_at":    "2030-01-02T03:04:05Z",
		"email":         "user@example.com",
		"user_id":       "u-1",
		"tenant_id":     "legacy-tenant",
		"tenant_memberships": {"legacy-tenant": ["owner"]}
	}`
	var got Session
	if err := json.Unmarshal([]byte(legacy), &got); err != nil {
		t.Fatalf("Unmarshal legacy session: %v", err)
	}
	if got.IDToken != "tok-abc" {
		t.Fatalf("IDToken = %q, want tok-abc", got.IDToken)
	}
	if got.Email != "user@example.com" {
		t.Fatalf("Email = %q, want user@example.com", got.Email)
	}
	// Legacy tenant fields are silently discarded on unmarshal — no error,
	// no panic, no field populated.
	wantExpiry := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	if !got.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("ExpiresAt = %v, want %v", got.ExpiresAt, wantExpiry)
	}
}

// TestSessionMarshalOmitsLegacyFields verifies that newly-created sessions
// do not serialize with tenant_id or tenant_memberships fields.
func TestSessionMarshalOmitsLegacyFields(t *testing.T) {
	t.Parallel()
	session := Session{
		IDToken:   "tok",
		Email:     "u@example.com",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	data, err := json.Marshal(session)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("round-trip unmarshal: %v", err)
	}
	for _, forbidden := range []string{"tenant_id", "tenant_memberships"} {
		if _, ok := raw[forbidden]; ok {
			t.Errorf("Session JSON contains forbidden field %q: %s", forbidden, data)
		}
	}
}
