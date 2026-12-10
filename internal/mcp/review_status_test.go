package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/mcp"
)

// stubForwarder is a test ReviewStatusForwarder that records call counts
// and returns a configurable result. Used by the handler-level tests to
// verify routing decisions without needing an HTTP server.
type stubForwarder struct {
	calls   atomic.Int32
	result  *mcp.PersistedReviewStatus
	err     error
	gotID   string
	gotCtx  context.Context
	gotOnce atomic.Bool
}

func (s *stubForwarder) FetchPersisted(ctx context.Context, sessionID string) (*mcp.PersistedReviewStatus, error) {
	s.calls.Add(1)
	// Capture-once so concurrent callers don't tear the captured fields.
	if s.gotOnce.CompareAndSwap(false, true) {
		s.gotID = sessionID
		s.gotCtx = ctx
	}
	return s.result, s.err
}

// callStatus invokes the shared HandleReviewStatus handler for a given
// session_id, returning both the result and any error (returned errors
// are typically nil because tool errors come back as content text on
// the result).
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

// reviewStatusText extracts the text content from a CallToolResult. Tool
// errors and successful JSON payloads both come back as text content;
// the caller distinguishes by inspecting IsError.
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

// TestHandleReviewStatus_TrackerHit_DoesNotCallForwarder asserts that
// when the tracker has an in-flight session, the handler returns the
// local status WITHOUT calling the cloud forwarder. This protects the
// latency-sensitive async polling path: a streaming review polled at
// human cadence must not be forced through a network round-trip on
// every cursor advance.
func TestHandleReviewStatus_TrackerHit_DoesNotCallForwarder(t *testing.T) {
	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	sessionID := tracker.Start("code-review")
	tracker.Append(sessionID, "progress: parsing")
	tracker.Append(sessionID, "progress: linting")

	fwd := &stubForwarder{}
	res := callStatus(t, tracker, fwd, sessionID)
	if res.IsError {
		t.Fatalf("expected success result, got error: %s", reviewStatusText(t, res))
	}

	body := reviewStatusText(t, res)
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode body: %v\nbody=%s", err, body)
	}
	if got["session_id"] != sessionID {
		t.Errorf("session_id = %v, want %s", got["session_id"], sessionID)
	}
	msgs, _ := got["messages"].([]any)
	if len(msgs) != 2 {
		t.Errorf("messages len = %d, want 2", len(msgs))
	}
	if fwd.calls.Load() != 0 {
		t.Errorf("forwarder called %d times for tracker-hit; want 0", fwd.calls.Load())
	}
}

// TestHandleReviewStatus_TrackerMissNoForwarder_ReturnsUnknownSession
// asserts that in a local-only deployment (forwarder == nil), the
// pre-fix behavior is preserved: a tracker miss returns the original
// "unknown session" error so existing local-only callers see no
// semantic change.
func TestHandleReviewStatus_TrackerMissNoForwarder_ReturnsUnknownSession(t *testing.T) {
	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	res := callStatus(t, tracker, nil, "nonexistent")
	if !res.IsError {
		t.Fatalf("expected error result for unknown session, got success: %s", reviewStatusText(t, res))
	}
	body := reviewStatusText(t, res)
	if !strings.Contains(body, "unknown review session") {
		t.Errorf("error body = %q, expected to contain 'unknown review session'", body)
	}
	if strings.Contains(body, "backend unreachable") {
		t.Errorf("local-only mode must NOT report backend-unreachable: %q", body)
	}
}

// TestHandleReviewStatus_TrackerMissCloudHit_ReturnsPersistedStatus is
// the load-bearing happy-path closure for this fix: a session unknown
// to the local tracker AND a non-nil forwarder returning a persisted
// row must surface as a ReviewStatus carrying the verdict,
// completed_at, and findings_count from the cloud BQ-fallback path.
// This is the primary verification that
// `*action=status session_id=...` now answers cloud-persisted sessions.
func TestHandleReviewStatus_TrackerMissCloudHit_ReturnsPersistedStatus(t *testing.T) {
	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	completedAt := time.Date(2026, 5, 20, 9, 0, 0, 0, time.UTC)
	findings := int64(2)
	fwd := &stubForwarder{
		result: &mcp.PersistedReviewStatus{
			State:         "COMPLETE",
			Terminal:      true,
			Verdict:       "APPROVED",
			CompletedAt:   &completedAt,
			FindingsCount: &findings,
		},
	}

	res := callStatus(t, tracker, fwd, "cloud-only-session")
	if res.IsError {
		t.Fatalf("expected success result, got error: %s", reviewStatusText(t, res))
	}
	body := reviewStatusText(t, res)

	var got mcp.ReviewStatus
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode body: %v\nbody=%s", err, body)
	}
	if got.SessionID != "cloud-only-session" {
		t.Errorf("session_id = %q, want cloud-only-session", got.SessionID)
	}
	if !got.Done {
		t.Errorf("Done = false; want true for terminal persisted session")
	}
	if got.Verdict != "APPROVED" {
		t.Errorf("Verdict = %q, want APPROVED", got.Verdict)
	}
	if got.CompletedAt == nil || !got.CompletedAt.Equal(completedAt) {
		t.Errorf("CompletedAt = %v, want %v", got.CompletedAt, completedAt)
	}
	if got.FindingsCount == nil || *got.FindingsCount != findings {
		t.Errorf("FindingsCount = %v, want %d", got.FindingsCount, findings)
	}

	if fwd.calls.Load() != 1 {
		t.Errorf("forwarder calls = %d, want 1", fwd.calls.Load())
	}
	if fwd.gotID != "cloud-only-session" {
		t.Errorf("forwarder got session_id = %q, want cloud-only-session", fwd.gotID)
	}
}

// TestHandleReviewStatus_TrackerMissCloud404_ReturnsUnknownSession
// asserts that a cloud-side 404 (the session genuinely does not exist
// anywhere — neither in-memory nor in BQ) is surfaced as an unknown-
// session error, NOT a backend-unreachable error. The agent should
// treat this as terminal-not-found.
func TestHandleReviewStatus_TrackerMissCloud404_ReturnsUnknownSession(t *testing.T) {
	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	fwd := &stubForwarder{
		err: fmt.Errorf("%w: ghost", mcp.ErrUnknownReviewSession),
	}

	res := callStatus(t, tracker, fwd, "ghost")
	if !res.IsError {
		t.Fatalf("expected error result, got success: %s", reviewStatusText(t, res))
	}
	body := reviewStatusText(t, res)
	if !strings.Contains(body, "unknown review session") {
		t.Errorf("error body = %q, expected to contain 'unknown review session'", body)
	}
	if strings.Contains(body, "backend unreachable") {
		t.Errorf("404 from cloud must NOT be reported as backend-unreachable: %q", body)
	}
}

// TestHandleReviewStatus_TrackerMissCloudUnreachable_ReturnsBackendUnreachable
// asserts that when the cloud fallback fails for a non-404 reason
// (5xx, network failure, auth/token failure), the MCP caller sees the
// distinct backend-unreachable wording. This is the key UX guarantee
// the task acceptance criteria require: callers can distinguish
// "session does not exist" from "I cannot tell you because the
// backend is down".
func TestHandleReviewStatus_TrackerMissCloudUnreachable_ReturnsBackendUnreachable(t *testing.T) {
	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	fwd := &stubForwarder{
		err: fmt.Errorf("%w: http: connection refused", mcp.ErrReviewStatusBackendUnreachable),
	}

	res := callStatus(t, tracker, fwd, "any-session")
	if !res.IsError {
		t.Fatalf("expected error result, got success: %s", reviewStatusText(t, res))
	}
	body := reviewStatusText(t, res)
	if !strings.Contains(body, "backend unreachable") {
		t.Errorf("error body = %q, expected to contain 'backend unreachable'", body)
	}
	// "review status backend unreachable" naturally contains the word
	// "session" via the wrapped error message but MUST NOT contain the
	// phrase "unknown review session" which is the sentinel used to
	// signal a true terminal-not-found.
	if strings.Contains(body, "unknown review session") {
		t.Errorf("backend-unreachable error must NOT be reported as 'unknown review session': %q", body)
	}
}

// TestHandleReviewStatus_NilTracker_ReturnsTrackingNotAvailable preserves
// the pre-fix safety check: if the host wires HandleReviewStatus without
// a tracker, callers see a clear "tracking not available" message rather
// than a nil-deref panic.
func TestHandleReviewStatus_NilTracker_ReturnsTrackingNotAvailable(t *testing.T) {
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"session_id": "anything"}
	res, err := mcp.HandleReviewStatus(context.Background(), nil, nil, req)
	if err != nil {
		t.Fatalf("HandleReviewStatus returned err: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error result for nil tracker, got success")
	}
	body := reviewStatusText(t, res)
	if !strings.Contains(body, "not available") {
		t.Errorf("body = %q, expected to contain 'not available'", body)
	}
}

// TestHandleReviewStatus_NoSessionID_ListsActiveReviews preserves the
// existing "list mode" semantics: omitting session_id returns the
// tracker's snapshot of in-flight reviews. Cloud fallback is NOT
// triggered for the listing branch (there is no cloud equivalent of
// "show my open reviews" that would be useful here).
func TestHandleReviewStatus_NoSessionID_ListsActiveReviews(t *testing.T) {
	tracker := mcp.NewReviewTracker(20, 10*time.Minute)
	tracker.Start("code-review")
	tracker.Start("design-review")

	fwd := &stubForwarder{}
	res := callStatus(t, tracker, fwd, "")
	if res.IsError {
		t.Fatalf("expected success result, got error: %s", reviewStatusText(t, res))
	}
	body := reviewStatusText(t, res)
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode body: %v\nbody=%s", err, body)
	}
	reviews, ok := got["reviews"].([]any)
	if !ok {
		t.Fatalf("reviews field missing or wrong type: %#v", got["reviews"])
	}
	if len(reviews) != 2 {
		t.Errorf("reviews len = %d, want 2", len(reviews))
	}
	if fwd.calls.Load() != 0 {
		t.Errorf("forwarder called %d times for list-mode; want 0", fwd.calls.Load())
	}
}

// Sanity guard: errors.Is must continue to work for sentinel chains so
// SanitizeError + downstream callers can keep distinguishing the two
// failure surfaces. This protects against accidental wrapping changes
// in either review_status.go or review_status_http.go.
func TestReviewStatusSentinels_ErrorsIs(t *testing.T) {
	wrappedUnknown := fmt.Errorf("ctx: %w: more text", mcp.ErrUnknownReviewSession)
	wrappedUnreachable := fmt.Errorf("ctx: %w: more text", mcp.ErrReviewStatusBackendUnreachable)
	if !errors.Is(wrappedUnknown, mcp.ErrUnknownReviewSession) {
		t.Error("errors.Is failed for wrapped ErrUnknownReviewSession")
	}
	if !errors.Is(wrappedUnreachable, mcp.ErrReviewStatusBackendUnreachable) {
		t.Error("errors.Is failed for wrapped ErrReviewStatusBackendUnreachable")
	}
	if errors.Is(wrappedUnknown, mcp.ErrReviewStatusBackendUnreachable) {
		t.Error("unknown-session must not be classified as backend-unreachable")
	}
	if errors.Is(wrappedUnreachable, mcp.ErrUnknownReviewSession) {
		t.Error("backend-unreachable must not be classified as unknown-session")
	}
}
