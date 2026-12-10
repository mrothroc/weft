package reviewstatus_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/reviewstatus"
)

// makeTokenFn returns a TokenFunc that always returns the given token.
func makeTokenFn(tok string) mcp.TokenFunc {
	return mcp.TokenFunc(func(_ context.Context) (string, error) { return tok, nil })
}

// makeTenantFn returns a TenantFunc that always returns the given tenant.
func makeTenantFn(t string) mcp.TenantFunc {
	return mcp.TenantFunc(func(_ context.Context) (string, error) { return t, nil })
}

// jwtShaped is a token shaped like a JWT (two dots) so the fetcher will
// set Authorization: Bearer in addition to X-BFF-Token.
const jwtShaped = "aaa.bbb.ccc"

// TestHTTPReviewStatusFetcher_Success_PopulatesAllFields verifies that
// a 200 response from the cloud BFF is decoded into the full set of
// PersistedReviewStatus fields. This is the load-bearing happy path that
// closes the gap where MCP `*action=status session_id=...` returned
// "unknown session" for cloud-persisted sessions. The decoded body
// becomes a ReviewStatus surface via persistedReviewStatusToReviewStatus
// in review_status.go, so verifying every field round-trips here is what
// proves the caller will see verdict + completed_at + findings_count.
func TestHTTPReviewStatusFetcher_Success_PopulatesAllFields(t *testing.T) {
	completedAt := time.Date(2026, 5, 20, 12, 30, 0, 0, time.UTC)
	lastProgress := completedAt
	findings := int64(3)
	body := `{
        "state": "COMPLETE",
        "terminal": true,
        "verdict": "NEEDS_REVISION",
        "completed_at": "2026-05-20T12:30:00Z",
        "findings_count": 3,
        "last_progress_at": "2026-05-20T12:30:00Z",
        "diagnostic_code": "",
        "diagnostic_message": "",
        "pending_tool_calls": [],
        "inactivity_threshold_seconds": 60
    }`

	var (
		gotAuth   string
		gotBFF    string
		gotTenant string
		gotPath   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotBFF = r.Header.Get("X-BFF-Token")
		gotTenant = r.Header.Get("X-Tenant-ID")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn(jwtShaped), makeTenantFn("tenant-1"))
	got, err := f.FetchPersisted(context.Background(), "sess-xyz")
	if err != nil {
		t.Fatalf("FetchPersisted: %v", err)
	}
	if got == nil {
		t.Fatal("FetchPersisted returned nil status")
	}

	// Each assertion fails independently so a regression surfaces the
	// specific field that drifted rather than masking the others.
	if got.State != "COMPLETE" {
		t.Errorf("State = %q, want COMPLETE", got.State)
	}
	if !got.Terminal {
		t.Errorf("Terminal = %v, want true", got.Terminal)
	}
	if got.Verdict != "NEEDS_REVISION" {
		t.Errorf("Verdict = %q, want NEEDS_REVISION", got.Verdict)
	}
	if got.CompletedAt == nil || !got.CompletedAt.Equal(completedAt) {
		t.Errorf("CompletedAt = %v, want %v", got.CompletedAt, completedAt)
	}
	if got.FindingsCount == nil || *got.FindingsCount != findings {
		t.Errorf("FindingsCount = %v, want %d", got.FindingsCount, findings)
	}
	if got.LastProgressAt == nil || !got.LastProgressAt.Equal(lastProgress) {
		t.Errorf("LastProgressAt = %v, want %v", got.LastProgressAt, lastProgress)
	}

	// Header propagation: every cloud-bound MCP querier (task_status,
	// worker_querier, etc.) sets Authorization (for JWT-shaped tokens),
	// X-BFF-Token (always), and X-Tenant-ID. This fetcher must match.
	if gotAuth != "Bearer "+jwtShaped {
		t.Errorf("Authorization header = %q, want %q", gotAuth, "Bearer "+jwtShaped)
	}
	if gotBFF != jwtShaped {
		t.Errorf("X-BFF-Token header = %q, want %q", gotBFF, jwtShaped)
	}
	if gotTenant != "tenant-1" {
		t.Errorf("X-Tenant-ID header = %q, want tenant-1", gotTenant)
	}
	if gotPath != "/review/sessions/sess-xyz/status" {
		t.Errorf("path = %q, want /review/sessions/sess-xyz/status", gotPath)
	}
}

// TestHTTPReviewStatusFetcher_NotFound_MapsToUnknownSession asserts that
// a 404 from the cloud surface (the cloud explicitly does not have this
// session anywhere — neither in-memory nor in BQ) maps to the distinct
// ErrUnknownReviewSession sentinel. Callers use errors.Is on this to
// surface "session does not exist" rather than "backend down" to the
// MCP agent, which drives different recovery loops (accept-not-found vs
// retry-with-backoff).
func TestHTTPReviewStatusFetcher_NotFound_MapsToUnknownSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("t"), makeTenantFn("ten"))
	_, err := f.FetchPersisted(context.Background(), "missing-session")
	if err == nil {
		t.Fatal("expected error for 404, got nil")
	}
	if !errors.Is(err, mcp.ErrUnknownReviewSession) {
		t.Errorf("error = %v, want errors.Is(ErrUnknownReviewSession)", err)
	}
	if errors.Is(err, mcp.ErrReviewStatusBackendUnreachable) {
		t.Errorf("error should NOT match ErrReviewStatusBackendUnreachable: %v", err)
	}
}

// TestHTTPReviewStatusFetcher_5xx_MapsToBackendUnreachable asserts that a
// 5xx response from the cloud is reported as backend-unreachable, not
// unknown-session. A 500 from the cloud is operationally identical to a
// network failure: we cannot say anything about whether the session
// exists.
func TestHTTPReviewStatusFetcher_5xx_MapsToBackendUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	t.Cleanup(srv.Close)

	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("t"), makeTenantFn("ten"))
	_, err := f.FetchPersisted(context.Background(), "sess")
	if err == nil {
		t.Fatal("expected error for 500, got nil")
	}
	if !errors.Is(err, mcp.ErrReviewStatusBackendUnreachable) {
		t.Errorf("error = %v, want errors.Is(ErrReviewStatusBackendUnreachable)", err)
	}
	if errors.Is(err, mcp.ErrUnknownReviewSession) {
		t.Errorf("error should NOT match ErrUnknownReviewSession: %v", err)
	}
}

// TestHTTPReviewStatusFetcher_NetworkError_MapsToBackendUnreachable
// asserts that a transport failure (server closed before call) is
// reported as backend-unreachable. This is the typical "cloud is down"
// case for an agent that must decide whether to retry.
func TestHTTPReviewStatusFetcher_NetworkError_MapsToBackendUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	url := srv.URL
	srv.Close() // immediate close so subsequent dials fail

	f := reviewstatus.NewHTTPReviewStatusFetcher(url, makeTokenFn("t"), makeTenantFn("ten"))
	_, err := f.FetchPersisted(context.Background(), "sess")
	if err == nil {
		t.Fatal("expected transport error, got nil")
	}
	if !errors.Is(err, mcp.ErrReviewStatusBackendUnreachable) {
		t.Errorf("error = %v, want errors.Is(ErrReviewStatusBackendUnreachable)", err)
	}
}

// TestHTTPReviewStatusFetcher_TokenFuncError_MapsToBackendUnreachable
// asserts that an auth-token-fetch failure does NOT leak through as
// "unknown session" — the agent must still be told the backend is
// effectively unreachable for it right now. Auth failures and network
// failures share the same recovery hint (re-authenticate or wait),
// while "unknown session" is a terminal-not-found that should not
// trigger a retry.
func TestHTTPReviewStatusFetcher_TokenFuncError_MapsToBackendUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("server should not have been called when token-fn errors")
	}))
	t.Cleanup(srv.Close)

	tokenErr := errors.New("auth: token expired")
	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL,
		mcp.TokenFunc(func(_ context.Context) (string, error) { return "", tokenErr }),
		makeTenantFn("ten"),
	)
	_, err := f.FetchPersisted(context.Background(), "sess")
	if err == nil {
		t.Fatal("expected token-fn error, got nil")
	}
	if !errors.Is(err, mcp.ErrReviewStatusBackendUnreachable) {
		t.Errorf("error = %v, want errors.Is(ErrReviewStatusBackendUnreachable)", err)
	}
	if errors.Is(err, mcp.ErrUnknownReviewSession) {
		t.Errorf("auth failure must NOT be classified as unknown-session: %v", err)
	}
}

// TestHTTPReviewStatusFetcher_EmptyToken_MapsToBackendUnreachable verifies
// the defensive empty-token guard. A buggy tokenFn that returns ("", nil) — for
// instance because the auth source is unconfigured and never errors —
// must NOT cause the fetcher to send an empty Authorization header and
// surface the resulting 401 as a generic backend-unreachable failure
// (which sends the operator chasing the wrong cause). The guard catches
// the missing-token case at the source and reports it with a clear
// "tokenFn returned empty token" message.
func TestHTTPReviewStatusFetcher_EmptyToken_MapsToBackendUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("server should not have been called when token is empty")
	}))
	t.Cleanup(srv.Close)

	// tokenFn returns ("", nil) — the silent-empty case the guard catches.
	emptyTokenFn := mcp.TokenFunc(func(_ context.Context) (string, error) { return "", nil })
	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, emptyTokenFn, makeTenantFn("ten"))
	_, err := f.FetchPersisted(context.Background(), "sess")
	if err == nil {
		t.Fatal("expected empty-token error, got nil")
	}
	if !errors.Is(err, mcp.ErrReviewStatusBackendUnreachable) {
		t.Errorf("error = %v, want errors.Is(ErrReviewStatusBackendUnreachable)", err)
	}
	// Surface the distinct empty-token cause in the error message so
	// operators can distinguish from a network-level failure.
	if !strings.Contains(err.Error(), "empty token") {
		t.Errorf("error message = %q, want substring 'empty token' for diagnostic clarity", err.Error())
	}
}

// TestHTTPReviewStatusFetcher_WhitespaceOnlyToken_MapsToBackendUnreachable
// guards the trim-then-check shape of the empty-token guard: a token
// composed entirely of whitespace is semantically the same as missing,
// since the BFF would reject the request. Treat it the same as "".
func TestHTTPReviewStatusFetcher_WhitespaceOnlyToken_MapsToBackendUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("server should not have been called when token is whitespace-only")
	}))
	t.Cleanup(srv.Close)

	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("   \t\n"), makeTenantFn("ten"))
	_, err := f.FetchPersisted(context.Background(), "sess")
	if err == nil {
		t.Fatal("expected empty-token error, got nil")
	}
	if !errors.Is(err, mcp.ErrReviewStatusBackendUnreachable) {
		t.Errorf("error = %v, want errors.Is(ErrReviewStatusBackendUnreachable)", err)
	}
	if !strings.Contains(err.Error(), "empty token") {
		t.Errorf("error message = %q, want substring 'empty token'", err.Error())
	}
}

// TestHTTPReviewStatusFetcher_BadJSON_MapsToBackendUnreachable asserts
// that an unparseable response body is treated as backend-unreachable
// (the cloud responded with something we cannot interpret — equivalent
// to it being effectively down for our purposes).
func TestHTTPReviewStatusFetcher_BadJSON_MapsToBackendUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{not valid json`))
	}))
	t.Cleanup(srv.Close)

	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("t"), makeTenantFn("ten"))
	_, err := f.FetchPersisted(context.Background(), "sess")
	if err == nil {
		t.Fatal("expected decode error, got nil")
	}
	if !errors.Is(err, mcp.ErrReviewStatusBackendUnreachable) {
		t.Errorf("error = %v, want errors.Is(ErrReviewStatusBackendUnreachable)", err)
	}
}

// TestHTTPReviewStatusFetcher_EscapesPathSegment guards against URL
// injection / path-traversal via session_id: the segment must be
// PathEscape'd so an MCP caller cannot reshape the request URL into a
// different endpoint by passing a sessionID containing slashes or
// query characters. The server receives the escaped path verbatim.
func TestHTTPReviewStatusFetcher_EscapesPathSegment(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"COMPLETE","terminal":true}`))
	}))
	t.Cleanup(srv.Close)

	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("t"), makeTenantFn("ten"))
	// Session ID with a path separator + query character. PathEscape
	// turns `/` into `%2F` and `?` into `%3F`.
	if _, err := f.FetchPersisted(context.Background(), "weird/id?evil"); err != nil {
		t.Fatalf("FetchPersisted: %v", err)
	}
	want := "/review/sessions/weird%2Fid%3Fevil/status"
	if gotPath != want {
		t.Errorf("server saw path %q, want %q", gotPath, want)
	}
}

// TestHTTPReviewStatusFetcher_OpaqueToken_OmitsAuthorizationHeader covers
// the established pattern from task_status_http.go: only JWT-shaped
// tokens (two dots) get the Authorization: Bearer header; opaque tokens
// ride only on X-BFF-Token. This keeps the cloud BFF's two auth surfaces
// independent so a non-JWT path-key can be used in environments that
// don't issue JWTs.
func TestHTTPReviewStatusFetcher_OpaqueToken_OmitsAuthorizationHeader(t *testing.T) {
	var gotAuth, gotBFF string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotBFF = r.Header.Get("X-BFF-Token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"COMPLETE","terminal":true}`))
	}))
	t.Cleanup(srv.Close)

	opaque := "opaque-bff-key"
	f := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn(opaque), makeTenantFn("ten"))
	if _, err := f.FetchPersisted(context.Background(), "sess"); err != nil {
		t.Fatalf("FetchPersisted: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("Authorization header set with opaque token: %q", gotAuth)
	}
	if gotBFF != opaque {
		t.Errorf("X-BFF-Token = %q, want %q", gotBFF, opaque)
	}
}
