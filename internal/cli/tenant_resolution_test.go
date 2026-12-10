package cli

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/auth"
)

// makeJWT builds a JWT-shaped string with the supplied payload claims.
// Header and signature are placeholders — the helper never verifies them.
func makeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	body := base64.RawURLEncoding.EncodeToString(payload)
	return header + "." + body + ".sig"
}

func TestResolveTenantFromSession_NilSession(t *testing.T) {
	got := resolveTenantFromSession(nil)
	if got.OK || got.TenantID != "" || len(got.Candidates) != 0 {
		t.Fatalf("nil session: got %+v, want zero", got)
	}
}

func TestResolveTenantFromSession_JWTTenantIDPrimary(t *testing.T) {
	// The JWT tenant_id claim is now the primary resolution path.
	idToken := makeJWT(t, map[string]any{"tenant_id": "from-jwt"})
	session := &auth.Session{IDToken: idToken}
	got := resolveTenantFromSession(session)
	if !got.OK || got.TenantID != "from-jwt" {
		t.Fatalf("jwt tenant_id: got %+v, want from-jwt", got)
	}
}

func TestResolveTenantFromSession_JWTSingleTenantID(t *testing.T) {
	idToken := makeJWT(t, map[string]any{"tenant_id": "personal-abc"})
	session := &auth.Session{IDToken: idToken}
	got := resolveTenantFromSession(session)
	if !got.OK || got.TenantID != "personal-abc" {
		t.Fatalf("jwt tenant_id: got %+v, want personal-abc", got)
	}
}

func TestResolveTenantFromSession_JWTTenantIDsSingleton(t *testing.T) {
	// `tenant_ids` with exactly one entry resolves unambiguously.
	idToken := makeJWT(t, map[string]any{"tenant_ids": []string{"only-one"}})
	session := &auth.Session{IDToken: idToken}
	got := resolveTenantFromSession(session)
	if !got.OK || got.TenantID != "only-one" {
		t.Fatalf("singleton tenant_ids: got %+v, want only-one", got)
	}
}

func TestResolveTenantFromSession_JWTTenantIDsAmbiguous(t *testing.T) {
	idToken := makeJWT(t, map[string]any{"tenant_ids": []string{"b", "a", "c", " a "}})
	session := &auth.Session{IDToken: idToken}
	got := resolveTenantFromSession(session)
	if got.OK {
		t.Fatalf("ambiguous candidates should not be ok: %+v", got)
	}
	if got.TenantID != "" {
		t.Fatalf("ambiguous candidates should leave TenantID empty: %+v", got)
	}
	wantCandidates := []string{"a", "b", "c"}
	if !reflect.DeepEqual(got.Candidates, wantCandidates) {
		t.Fatalf("candidates = %v, want %v (sorted, dedup, trimmed)", got.Candidates, wantCandidates)
	}
}

func TestResolveTenantFromSession_MalformedJWTFallsThrough(t *testing.T) {
	// Bad token + no other source = unresolved, no error.
	session := &auth.Session{IDToken: "not-a-jwt"}
	got := resolveTenantFromSession(session)
	if got.OK || got.TenantID != "" || len(got.Candidates) != 0 {
		t.Fatalf("malformed jwt: got %+v, want zero", got)
	}
}

func TestResolveTenantFromSession_EmptyJWTPayload(t *testing.T) {
	// Three-part token but middle segment isn't valid base64.
	session := &auth.Session{IDToken: "header.@@@bad@@@.sig"}
	got := resolveTenantFromSession(session)
	if got.OK {
		t.Fatalf("bad base64: got %+v, want unresolved", got)
	}
}

func TestResolveTenantFromSession_JWTWithoutTenantClaim(t *testing.T) {
	idToken := makeJWT(t, map[string]any{"sub": "user-1", "email": "u@example.com"})
	session := &auth.Session{IDToken: idToken}
	got := resolveTenantFromSession(session)
	if got.OK {
		t.Fatalf("no tenant claim: got %+v, want unresolved", got)
	}
}

func TestResolveTenantFromSession_JWTAmbiguousReturnsAllCandidates(t *testing.T) {
	// A JWT with multiple tenant_ids is unresolvable and must surface all
	// candidates (sorted). There is no membership fallback — the JWT is
	// the sole resolution source since Session.TenantMemberships was removed.
	idToken := makeJWT(t, map[string]any{"tenant_ids": []string{"jwt-x", "jwt-y"}})
	session := &auth.Session{IDToken: idToken}
	got := resolveTenantFromSession(session)
	if got.OK {
		t.Fatalf("expected ambiguous, got %+v", got)
	}
	if !reflect.DeepEqual(got.Candidates, []string{"jwt-x", "jwt-y"}) {
		t.Fatalf("candidates = %v, want jwt-x,jwt-y", got.Candidates)
	}
}

func TestNormalizeCandidates_DedupTrimSort(t *testing.T) {
	got := normalizeCandidates([]string{"  b ", "a", "a", "", "c", "b"})
	want := []string{"a", "b", "c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeCandidates = %v, want %v", got, want)
	}
}

func TestNormalizeCandidates_AllEmpty(t *testing.T) {
	got := normalizeCandidates([]string{"", "  ", "\t"})
	if got != nil {
		t.Fatalf("normalizeCandidates = %v, want nil", got)
	}
}
