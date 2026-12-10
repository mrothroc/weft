package mcp

import (
	"context"
	"errors"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// ErrReviewStatusBackendUnreachable is returned when a review-status lookup
// falls through to a remote status backend and the call cannot be completed.
// Callers can errors.Is-check this sentinel to distinguish a retryable backend
// issue from ErrUnknownReviewSession.
var ErrReviewStatusBackendUnreachable = errors.New("review status backend unreachable")

// PersistedReviewStatus is the neutral terminal status snapshot returned by a
// ReviewStatusForwarder when an in-process tracker no longer has the session.
// All fields are optional on the wire; absent fields mean "not surfaced by
// this backend" rather than a negative value.
type PersistedReviewStatus struct {
	State             string          `json:"state"`
	Terminal          bool            `json:"terminal"`
	Verdict           string          `json:"verdict,omitempty"`
	CompletedAt       *time.Time      `json:"completed_at,omitempty"`
	FindingsCount     *int64          `json:"findings_count,omitempty"`
	Findings          []reviewFinding `json:"findings,omitempty"`
	LastProgressAt    *time.Time      `json:"last_progress_at,omitempty"`
	DiagnosticCode    string          `json:"diagnostic_code,omitempty"`
	DiagnosticMessage string          `json:"diagnostic_message,omitempty"`
}

// ReviewStatusForwarder abstracts the remote fallback used by
// HandleReviewStatus when a session is not present in the in-process
// ReviewTracker. Provider plugins own concrete transport implementations;
// tests can stub it.
//
// Implementations should map outcomes to the package-level sentinels:
//
//   - cloud 404               -> ErrUnknownReviewSession (the session
//     genuinely does not exist anywhere)
//   - transport / 5xx /
//     decode / auth failure   -> ErrReviewStatusBackendUnreachable
//
// The handler routes on those sentinels via errors.Is to produce two
// distinct MCP errors, so an agent's recovery loop can differ: a missing
// session is an acceptable terminal, an unreachable backend is a retry-
// with-backoff condition.
//
// NOT consolidated with CloudStatusFetcher
// -------------------------------------------------------------------------
//
// This package also declares a sibling interface, CloudStatusFetcher
// (review_tracker.go), with shape
// `Fetch(sessionID) (*CloudStatusSnapshot, error)`. Both reach the
// SAME cloud BFF GET /review/sessions/{id}/status endpoint, but they
// serve genuinely different code paths and an earlier design decision kept them
// separate rather than force one shape:
//
//   - ReviewStatusForwarder (this interface): called on tracker MISS —
//     the session is not in the in-process tracker, so the caller
//     wants the terminal / persisted answer (verdict, completed_at,
//     findings, diagnostic). PersistedReviewStatus carries the
//     BQ-backed terminal slice.
//
//   - CloudStatusFetcher (review_tracker.go): called on tracker HIT for
//     a review that was attached to a cloud session via
//     AttachCloudSession — the caller already has the SSE-streamed
//     messages locally and wants to ENRICH the local ReviewStatus with
//     liveness fields (LastProgressAt, inactivity threshold,
//     DiagnosticCode/Message). CloudStatusSnapshot is a liveness
//     slice, not a terminal one.
//
// Forcing one interface would either make CloudStatusFetcher callers
// pay for terminal fields they ignore, or make ReviewStatusForwarder
// consumers re-call to populate liveness fields the BQ-fallback path
// doesn't even own. The two surfaces are different by design.
//
// Cross-reference: the cloud plugin carries a matching
// ReviewStatusForwarder / PersistedReviewStatus pair and the same
// decline-with-cross-link rationale symmetrically.
// This block is the weft-side mirror of that rationale.
type ReviewStatusForwarder interface {
	FetchPersisted(ctx context.Context, sessionID string) (*PersistedReviewStatus, error)
}

// HandleReviewStatus is the shared handler for the "status" action
// across code, designs, and releases tools. Routing is local-tracker
// first, cloud-fallback second:
//
//  1. Look up the session in the in-process tracker. If present, return
//     the local status (preserving async/streaming progress messages
//     that live only in the tracker).
//  2. On tracker miss (ErrUnknownReviewSession), if a forwarder is
//     wired in, call the cloud BFF's /review/sessions/{id}/status
//     endpoint. A 200 returns a ReviewStatus populated from the
//     persisted verdict, completed_at, and findings_count. A 404 is
//     surfaced as the original unknown-session error; transport /
//     decode / 5xx is surfaced as the distinct backend-unreachable
//     error.
//  3. On tracker miss with no forwarder (local-only deployment),
//     surface the original unknown-session error — semantics
//     unchanged from before this fix.
//
// Cloud-fallback only fires when the caller passed a session_id; the
// no-session_id branch (list all active reviews) still returns the
// tracker's snapshot, because there is no cloud equivalent of "list
// my active reviews" that would be useful here.
func HandleReviewStatus(ctx context.Context, tracker *ReviewTracker, forwarder ReviewStatusForwarder, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if tracker == nil {
		return gomcp.NewToolResultError("review status tracking is not available"), nil
	}

	sessionID := StringArg(req.Params.Arguments, "session_id")
	if sessionID == "" {
		// No session_id: list all active reviews.
		summaries := tracker.List()
		return JsonResult(map[string]any{"reviews": summaries})
	}

	// With session_id: get progress for a specific review.
	cursor := 0
	if v, ok := req.Params.Arguments["cursor"].(float64); ok {
		cursor = int(v)
	}

	status, err := tracker.Get(sessionID, cursor)
	if err == nil {
		return JsonResult(status)
	}

	// Tracker error path: fall through to cloud only on "unknown
	// session" — every other tracker error is a local problem the
	// caller should see as-is.
	if !errors.Is(err, ErrUnknownReviewSession) {
		return SanitizeError("review_status", err)
	}

	if forwarder == nil {
		// Local-only deployment: preserve the original unknown-session
		// error rather than silently inventing a backend.
		return SanitizeError("review_status", err)
	}

	// Cloud fallback. Surface persisted verdict/completed_at/findings
	// when the cloud has a record; otherwise propagate the cloud's
	// classification so the caller can tell "really does not exist"
	// (ErrUnknownReviewSession) apart from "cannot ask cloud right now"
	// (ErrReviewStatusBackendUnreachable).
	persisted, fetchErr := forwarder.FetchPersisted(ctx, sessionID)
	if fetchErr != nil {
		return SanitizeError("review_status", fetchErr)
	}

	return JsonResult(persistedReviewStatusToReviewStatus(sessionID, persisted))
}

// persistedReviewStatusToReviewStatus maps the cloud-side persisted
// session shape onto the local ReviewStatus the MCP caller already
// understands. Messages is empty (the persisted endpoint surfaces
// terminal state, not the streaming SSE log); Done is set from the
// cloud's Terminal flag so callers can drive their done-state checks
// uniformly.
//
// Structured Findings now ride the typed ReviewStatus.Findings field so
// designs action=status returns actionable findings instead of an empty
// Messages list. Findings are NOT stuffed into Messages: Messages is the SSE
// streaming log (genuinely empty for a BQ-fallback session), and the
// acceptance criterion is "structured findings, not messages:[]". Mirrors the
// cloud plugin surfacing the same findings under Result["findings"].
func persistedReviewStatusToReviewStatus(sessionID string, p *PersistedReviewStatus) *ReviewStatus {
	if p == nil {
		return &ReviewStatus{SessionID: sessionID}
	}
	return &ReviewStatus{
		SessionID:         sessionID,
		Messages:          []string{},
		Cursor:            0,
		Done:              p.Terminal,
		Verdict:           p.Verdict,
		CompletedAt:       p.CompletedAt,
		FindingsCount:     p.FindingsCount,
		Findings:          p.Findings,
		LastProgressAt:    p.LastProgressAt,
		DiagnosticCode:    p.DiagnosticCode,
		DiagnosticMessage: p.DiagnosticMessage,
	}
}
