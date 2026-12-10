// Package bffauth owns the cloud BFF auth-header assembly used by the
// weft-local plugin's cloud-bound HTTP callers (e.g. the review-status
// forwarder). It is intentionally plugin-side: X-BFF-Token / X-Tenant-ID
// are provider (cloud BFF) protocol details, so the neutral host core must
// not assemble them. The host supplies only the neutral mcp.TokenFunc /
// mcp.TenantFunc accessors; this package turns them into the canonical
// header block.
package bffauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"wefthq.dev/weft/internal/mcp"
)

// ErrEmptyBFFToken is returned by SetBFFAuthHeaders when the token
// function succeeds but yields a blank token. TokenFunc implementations
// are expected to return a non-nil error on failure, but a buggy
// implementation could return ("", nil) for an unauthenticated caller.
// Without this guard the request would go out with an empty X-BFF-Token,
// the BFF would respond 401, and the operator would chase a
// network-failure red herring instead of seeing the real config gap.
// The message deliberately contains "empty token" so log greps and
// existing diagnostics keep working.
var ErrEmptyBFFToken = errors.New("tokenFn returned empty token")

// SetBFFAuthHeaders resolves the auth token and tenant ID and applies the
// canonical BFF auth header set to req:
//
//   - Authorization: Bearer <token> — only when the token is JWT-shaped
//     (exactly two dots). The BFF's bearer middleware rejects opaque
//     session tokens, so sending them as Authorization turns an
//     otherwise-valid call into a 401.
//   - X-BFF-Token: <token> — always. The BFF auth middleware checks in
//     order: bearer token -> API key -> legacy service token.
//   - X-Tenant-ID: <tenant> — always.
//
// A blank token is rejected with ErrEmptyBFFToken before any header is
// set. Returned errors carry "auth token:" / "tenant ID:" prefixes so
// callers can wrap them with an operation prefix and preserve the
// established diagnostic shape (e.g. "list workers: auth token: ...").
//
// This is the single source of truth for BFF auth-header assembly; every
// cloud-bound HTTP client in the weft-local plugin must use it instead of
// hand-rolling the header block.
func SetBFFAuthHeaders(ctx context.Context, req *http.Request, tokenFn mcp.TokenFunc, tenantFn mcp.TenantFunc) error {
	token, err := tokenFn(ctx)
	if err != nil {
		return fmt.Errorf("auth token: %w", err)
	}
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("auth token: %w", ErrEmptyBFFToken)
	}
	if strings.Count(token, ".") == 2 {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-BFF-Token", token)

	tenantID, err := tenantFn(ctx)
	if err != nil {
		return fmt.Errorf("tenant ID: %w", err)
	}
	req.Header.Set("X-Tenant-ID", tenantID)
	return nil
}
