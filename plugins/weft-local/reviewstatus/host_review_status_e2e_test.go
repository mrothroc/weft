package reviewstatus_test

// End-to-end tests of the plugin's HTTPReviewStatusFetcher behind the host's
// review-status MCP handler: real HTTP wire bodies (the cloud BFF contract),
// unreachable-backend classification, and the local-async guard that the
// fetcher is not consulted for in-flight tracker sessions. Relocated from
// internal/mcp/review_status_test.go in the R3 host-test neutralization:
// the fetcher (wire decoding, error classification) is plugin behavior; the
// host handler is consumed through its exported API. Handler-level routing
// tests with a stub forwarder remain in internal/mcp.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/reviewstatus"
)

// callStatus invokes the shared HandleReviewStatus handler for a given
// session_id. Duplicated from the internal/mcp test package (package-local
// helpers cannot be imported across test packages).
func callStatus(t *testing.T, tracker *mcp.ReviewTracker, fwd mcp.ReviewStatusForwarder, sessionID string) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{}
	if sessionID != "" {
		req.Params.Arguments["session_id"] = sessionID
	}
	res, err := mcp.HandleReviewStatus(context.Background(), tracker, fwd, req)
	if err != nil {
		t.Fatalf("HandleReviewStatus returned err: %v", err)
	}
	return res
}

// reviewStatusText extracts the text content from a CallToolResult.
func reviewStatusText(t *testing.T, res *gomcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	for _, c := range res.Content {
		if tc, ok := c.(gomcp.TextContent); ok {
			return tc.Text
		}
	}
	t.Fatalf("no text content in result: %#v", res)
	return ""
}

// TestHandleReviewStatus_TrackerMissCloudHit_SurfacesFindings is the
// weft-local half of the persisted-findings fix: on a cloud BQ-fallback
// hit carrying structured findings, HandleReviewStatus MUST surface them
// so designs action=status returns actionable findings instead of
// messages:[]. Mirrors the cloud plugin's PersistedToReviewStatus
// surfacing (both layers share the SessionStatusResponse wire contract).
// Driven through the real HTTP fetcher (the wire body the cloud BFF
// returns) because the core-local reviewFinding type is unexported — the
// load-bearing assertion is on the decoded JSON body the MCP caller
// actually receives.
func TestHandleReviewStatus_TrackerMissCloudHit_SurfacesFindings(t *testing.T) {
	body := `{
		"state": "COMPLETE",
		"terminal": true,
		"verdict": "NEEDS_REVISION",
		"findings_count": 2,
		"findings": [
			{"severity": "HIGH", "category": "ARCHITECTURE", "message": "missing rollback plan", "recommendation": "add one", "action_class": "AUTO_FIX"},
			{"severity": "MEDIUM", "category": "TESTING", "message": "no regression test"}
		],
		"pending_tool_calls": [],
		"inactivity_threshold_seconds": 60
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/review/sessions/cloud-findings-session/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	fwd := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("t.t.t"), makeTenantFn("ten1"))

	res := callStatus(t, tracker, fwd, "cloud-findings-session")
	if res.IsError {
		t.Fatalf("expected success result, got error: %s", reviewStatusText(t, res))
	}
	respBody := reviewStatusText(t, res)

	// Decode into a generic shape: the contract is the JSON the agent sees
	// (findings present, messages empty), independent of the unexported Go type.
	var got struct {
		Messages []string         `json:"messages"`
		Done     bool             `json:"done"`
		Findings []map[string]any `json:"findings"`
	}
	if err := json.Unmarshal([]byte(respBody), &got); err != nil {
		t.Fatalf("decode body: %v\nbody=%s", err, respBody)
	}
	// AC: findings are NOT stuffed into messages.
	if len(got.Messages) != 0 {
		t.Errorf("messages = %v, want empty (AC: structured findings, NOT messages:[])", got.Messages)
	}
	if !got.Done {
		t.Errorf("done = false, want true (terminal)")
	}
	if len(got.Findings) != 2 {
		t.Fatalf("findings len = %d, want 2 (persisted findings not surfaced)\nbody=%s", len(got.Findings), respBody)
	}
	if got.Findings[0]["severity"] != "HIGH" || got.Findings[0]["message"] != "missing rollback plan" {
		t.Errorf("findings[0] = %v, want HIGH/'missing rollback plan'", got.Findings[0])
	}
	if got.Findings[1]["category"] != "TESTING" {
		t.Errorf("findings[1].category = %v, want TESTING", got.Findings[1]["category"])
	}
}

// TestReviewStatusE2E_CloudModeSuccess wires the real HTTPReviewStatusFetcher
// against an httptest server simulating the cloud BFF and verifies the
// full pipeline: tracker miss -> HTTP GET /review/sessions/{id}/status
// -> persisted-row decode -> ReviewStatus surface carrying verdict +
// completed_at + findings_count. This is the integration scenario for
// completing a synchronous cloud review via MCP, immediately querying
// status, and asserting the response carries verdict + completed_at +
// findings_count from BQ. The cloud-side review service handler is
// exercised indirectly via the same JSON shape it returns from the
// BQ-fallback path.
func TestReviewStatusE2E_CloudModeSuccess(t *testing.T) {
	completedAt := time.Date(2026, 5, 21, 16, 45, 0, 0, time.UTC)
	body := `{
        "state": "COMPLETE",
        "terminal": true,
        "verdict": "APPROVED",
        "completed_at": "2026-05-21T16:45:00Z",
        "findings_count": 0,
        "last_progress_at": "2026-05-21T16:45:00Z",
        "pending_tool_calls": [],
        "inactivity_threshold_seconds": 60
    }`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/review/sessions/persisted-sess/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	fwd := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("t.t.t"), makeTenantFn("ten1"))

	res := callStatus(t, tracker, fwd, "persisted-sess")
	if res.IsError {
		t.Fatalf("expected success, got error: %s", reviewStatusText(t, res))
	}
	var got mcp.ReviewStatus
	if err := json.Unmarshal([]byte(reviewStatusText(t, res)), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}

	if got.Verdict != "APPROVED" {
		t.Errorf("Verdict = %q, want APPROVED", got.Verdict)
	}
	if got.CompletedAt == nil || !got.CompletedAt.Equal(completedAt) {
		t.Errorf("CompletedAt = %v, want %v", got.CompletedAt, completedAt)
	}
	if got.FindingsCount == nil || *got.FindingsCount != 0 {
		t.Errorf("FindingsCount = %v, want pointer-to-0", got.FindingsCount)
	}
	if !got.Done {
		t.Errorf("Done = false; want true")
	}
}

// TestReviewStatusE2E_CloudUnreachable wires a real fetcher pointed at a
// closed server, then asserts the MCP caller sees the distinct "backend
// unreachable" error — exactly what the task AC names ("synthetic
// cloud-unreachable -> distinct error fires"). The agent's recovery
// logic depends on this distinction.
func TestReviewStatusE2E_CloudUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	url := srv.URL
	srv.Close()

	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	fwd := reviewstatus.NewHTTPReviewStatusFetcher(url, makeTokenFn("t"), makeTenantFn("ten"))

	res := callStatus(t, tracker, fwd, "any-session")
	if !res.IsError {
		t.Fatalf("expected error result, got success: %s", reviewStatusText(t, res))
	}
	body := reviewStatusText(t, res)
	if !strings.Contains(body, "backend unreachable") {
		t.Errorf("body = %q, expected to contain 'backend unreachable'", body)
	}
	if strings.Contains(body, "unknown review session") {
		t.Errorf("body must not say 'unknown review session' for unreachable cloud: %q", body)
	}
}

// TestReviewStatusE2E_LocalAsyncUnchanged is the regression guard for
// the existing async/streaming path. An in-flight tracker entry must
// return cursor-based progress messages WITHOUT touching the cloud
// forwarder. The forwarder is a real HTTPReviewStatusFetcher whose
// server would fatal-the-test if it were ever called.
func TestReviewStatusE2E_LocalAsyncUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("cloud must not be called when tracker has the session")
	}))
	t.Cleanup(srv.Close)

	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	sessionID := tracker.Start("plan-review")
	tracker.Append(sessionID, "msg-1")
	tracker.Append(sessionID, "msg-2")

	fwd := reviewstatus.NewHTTPReviewStatusFetcher(srv.URL, makeTokenFn("t"), makeTenantFn("ten"))
	res := callStatus(t, tracker, fwd, sessionID)
	if res.IsError {
		t.Fatalf("expected success, got error: %s", reviewStatusText(t, res))
	}
	var got mcp.ReviewStatus
	if err := json.Unmarshal([]byte(reviewStatusText(t, res)), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if got.Done {
		t.Errorf("Done = true; want false for in-flight tracker session")
	}
	if len(got.Messages) != 2 {
		t.Errorf("messages len = %d, want 2", len(got.Messages))
	}
	// Verdict / CompletedAt / FindingsCount come ONLY from the cloud
	// fallback path. For a tracker-served response they must be empty/nil.
	if got.Verdict != "" {
		t.Errorf("Verdict = %q; tracker-served response must have empty verdict", got.Verdict)
	}
	if got.CompletedAt != nil {
		t.Errorf("CompletedAt = %v; tracker-served response must have nil CompletedAt", got.CompletedAt)
	}
}
