package reviewstatus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/bffauth"
)

// maxErrorBodyBytes caps how much of a non-2xx response body the
// fetcher reads back into the wrapped error. Large 5xx HTML pages from
// a misconfigured proxy would otherwise pin a megabyte+ of memory per
// failed lookup; 4KB is plenty for legitimate JSON error envelopes.
const maxErrorBodyBytes = 4096

// HTTPReviewStatusFetcher implements ReviewStatusForwarder by calling the
// cloud BFF's GET /review/sessions/{id}/status endpoint. A BQ-backed
// fallback was added to that endpoint so completed sessions whose
// in-memory entry has been evicted still return their persisted verdict,
// completed_at, and findings_count.
//
// The fetcher mirrors the established (apiURL, TokenFunc, TenantFunc)
// shape used by HTTPTaskStatusQuerier, HTTPWorkerQuerier, etc., so a
// single authClient closure pattern populates every cloud-bound MCP
// caller (see internal/app/app_executors.go).
type HTTPReviewStatusFetcher struct {
	apiURL   string
	tokenFn  mcp.TokenFunc
	tenantFn mcp.TenantFunc
	client   *http.Client
}

// NewHTTPReviewStatusFetcher constructs a fetcher rooted at apiURL with
// the given token + tenant accessors. Timeout is aggressive (30s) so a
// hung cloud cannot stall the local status response.
func NewHTTPReviewStatusFetcher(apiURL string, tokenFn mcp.TokenFunc, tenantFn mcp.TenantFunc) *HTTPReviewStatusFetcher {
	return &HTTPReviewStatusFetcher{
		apiURL:   apiURL,
		tokenFn:  tokenFn,
		tenantFn: tenantFn,
		client:   &http.Client{Timeout: 30 * time.Second},
	}
}

// FetchPersisted GETs /review/sessions/{sessionID}/status. The mapping
// from HTTP outcome to error sentinel is:
//
//   - 200 OK              -> *PersistedReviewStatus, nil
//   - 404 Not Found       -> nil, wrapped ErrUnknownReviewSession
//   - transport / 5xx /
//     decode / 4xx-other  -> nil, wrapped ErrReviewStatusBackendUnreachable
//
// Callers (HandleReviewStatus) use errors.Is to decide whether to
// surface "unknown session" or "backend unreachable" to the MCP agent;
// the two surfaces drive different recovery paths.
func (f *HTTPReviewStatusFetcher) FetchPersisted(ctx context.Context, sessionID string) (*mcp.PersistedReviewStatus, error) {
	if f == nil {
		return nil, fmt.Errorf("%w: fetcher not configured", mcp.ErrReviewStatusBackendUnreachable)
	}

	// PathEscape so an unexpected sessionID (path separators, query
	// characters, etc.) cannot reshape the request URL into a
	// different endpoint or break the BFF router. Cloud-side
	// sessionIDs are UUIDs in practice, but the value comes from MCP
	// input which we don't pre-validate.
	endpoint := strings.TrimRight(f.apiURL, "/") + "/review/sessions/" + url.PathEscape(sessionID) + "/status"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create request: %v", mcp.ErrReviewStatusBackendUnreachable, err)
	}

	// Auth failures (token-fetch error, blank token, tenant lookup
	// error) are treated as backend-unreachable rather than
	// unknown-session: from the agent's perspective the answer is
	// "cloud is not reachable for me right now" (which is true —
	// without credentials we cannot ask cloud anything), not "the
	// session does not exist". bffauth.SetBFFAuthHeaders is the canonical
	// header assembly (JWT-shaped tokens get Authorization, X-BFF-Token
	// always, blank tokens rejected with a distinct "empty token"
	// message so the missing-token cause is obvious in logs). It lives
	// plugin-side because X-BFF-Token / X-Tenant-ID are provider protocol.
	if err := bffauth.SetBFFAuthHeaders(ctx, httpReq, f.tokenFn, f.tenantFn); err != nil {
		return nil, fmt.Errorf("%w: %v", mcp.ErrReviewStatusBackendUnreachable, err)
	}

	resp, err := f.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: http: %v", mcp.ErrReviewStatusBackendUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s", mcp.ErrUnknownReviewSession, sessionID)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Cap the body read so a misbehaving proxy returning a huge
		// HTML 5xx page cannot pin large buffers per failed lookup.
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return nil, fmt.Errorf("%w: status %d: %s", mcp.ErrReviewStatusBackendUnreachable, resp.StatusCode, string(respBody))
	}

	var result mcp.PersistedReviewStatus
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", mcp.ErrReviewStatusBackendUnreachable, err)
	}

	return &result, nil
}
