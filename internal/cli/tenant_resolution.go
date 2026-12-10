// Tenant resolution from the active session for CLI commands.
//
// Background: `weft auth status` and `weft worker register` both need the
// active tenant ID. The session's IDToken carries `tenant_id` and/or
// `tenant_ids` claims in its JWT payload; this helper decodes those claims
// so the two commands behave consistently and tests have a single seam.
//
// This helper is intentionally CLI-private — it encodes presentation/UX
// fallback rules, not a stable contract. Promote to core/auth only if a
// non-CLI caller needs the same semantics.
package cli

import (
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"

	"wefthq.dev/weft/core/auth"
)

// tenantResolution describes the tenant(s) the active session encodes.
//
// Resolution order:
//  1. JWT "tenant_id" claim (single string).
//  2. JWT "tenant_ids" claim (string array). When len==1 it's unambiguous.
//
// Bad/missing JWT data never returns an error; callers decide how to react.
type tenantResolution struct {
	// TenantID is the single resolved tenant when unambiguous.
	// Empty when no tenant could be resolved or when the session encodes
	// multiple tenants.
	TenantID string

	// Candidates is the deduplicated, sorted list of tenants when the
	// session encodes more than one. Empty when TenantID is set or when
	// nothing could be resolved.
	Candidates []string

	// OK reports whether a single, unambiguous tenant ID was resolved.
	OK bool
}

// resolveTenantFromSession runs the resolution chain described on
// tenantResolution. A nil session yields a zero-value result with OK=false.
func resolveTenantFromSession(session *auth.Session) tenantResolution {
	if session == nil {
		return tenantResolution{}
	}

	// 1 + 2. JWT claims, when the IDToken is a parseable JWT.
	if claims, ok := decodeJWTPayload(session.IDToken); ok {
		if id := strings.TrimSpace(claims.TenantID); id != "" {
			return tenantResolution{TenantID: id, OK: true}
		}
		if normalized := normalizeCandidates(claims.TenantIDs); len(normalized) == 1 {
			return tenantResolution{TenantID: normalized[0], OK: true}
		} else if len(normalized) > 1 {
			return tenantResolution{Candidates: normalized}
		}
	}

	return tenantResolution{}
}

// jwtTenantClaims captures the two tenant-related claim shapes weft has
// shipped: a single `tenant_id` string and an array `tenant_ids`. The
// struct is local to this file because no other code path needs it.
type jwtTenantClaims struct {
	TenantID  string   `json:"tenant_id"`
	TenantIDs []string `json:"tenant_ids"`
}

// decodeJWTPayload base64url-decodes the middle segment of a JWT and
// unmarshals it into jwtTenantClaims. Returns ok=false on any error
// (malformed token, bad base64, bad JSON). The function deliberately
// does NOT verify signatures — the token has already been accepted by
// the upstream auth flow; we are only reading public claims for UX.
func decodeJWTPayload(idToken string) (jwtTenantClaims, bool) {
	if idToken == "" {
		return jwtTenantClaims{}, false
	}
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return jwtTenantClaims{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		// Some JWT libraries pad with '='; try standard URL encoding.
		payload, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return jwtTenantClaims{}, false
		}
	}
	var claims jwtTenantClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return jwtTenantClaims{}, false
	}
	return claims, true
}

// normalizeCandidates trims, drops empties, deduplicates, and sorts the
// supplied candidate IDs so the helper's output is deterministic regardless
// of map iteration order or upstream formatting.
func normalizeCandidates(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}
