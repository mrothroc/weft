package weftlocal

import (
	"time"

	"github.com/google/uuid"
)

// review_session.go carries the shared async-review envelope helpers used by
// the code, designs, and releases review handlers.
//
// weft-local runs reviews SYNCHRONOUSLY: the deterministic gates (plan,
// design structure, code static checks) complete in-process before the
// handler returns, and each CLI invocation spawns a fresh, stateless plugin
// subprocess. There is therefore no long-lived in-process session to poll
// across calls the way a cloud review provider maintains one.
//
// The --async flag and the status/review_status polling actions still exist on
// every review tool so a caller gets ONE response shape across the local
// (synchronous) and cloud (background) providers. Locally, an async request
// resolves immediately: wrapAsyncReview returns the inline review result under
// a fresh session_id with done=true, and the status poll (localReviewStatus)
// returns a well-formed terminal envelope for that session. A cloud review
// plugin, when active, supersedes these handlers with true background
// execution and real cross-process polling.

// newReviewSessionID mints a unique identifier for an async review session.
func newReviewSessionID() string {
	return uuid.NewString()
}

// asyncCompletedNote explains why a local async review is already done. It is
// surfaced on both the wrapAsyncReview envelope and the localReviewStatus poll
// so an agent that opts into --async understands the result is inline rather
// than pending.
const asyncCompletedNote = "weft-local runs reviews synchronously; this async review completed immediately and its result is inline. Cross-process status polling requires a review provider that supports it."

// wrapAsyncReview adapts a synchronous review result into the async response
// envelope. The original review fields (findings, score, disposition, status,
// passed, ...) are preserved at the top level so async callers keep every
// field the synchronous response carried; the session_id/done/state keys are
// additive.
func wrapAsyncReview(gateName string, result map[string]any) map[string]any {
	env := make(map[string]any, len(result)+5)
	for k, v := range result {
		env[k] = v
	}
	env["session_id"] = newReviewSessionID()
	env["gate_name"] = gateName
	env["done"] = true
	env["state"] = "completed"
	// timefmt-format-allow: process env var (WEFT_REVIEW_STARTED_AT), not a SQLite column; consumed by the child, never lexically compared
	env["started_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	env["note"] = asyncCompletedNote
	return env
}

// localReviewStatus is the status-poll response for the synchronous weft-local
// review provider. Because the async review result was returned inline by
// wrapAsyncReview and each CLI call is a fresh stateless subprocess, there is
// no pending session to stream: this returns a valid, terminal status envelope
// (session_id, state, done, cursor, empty messages) matching the cloud
// provider's status shape so a caller polling status?session_id=... gets a
// well-formed done response rather than an error.
func localReviewStatus(sessionID string, cursor int) map[string]any {
	if cursor < 0 {
		cursor = 0
	}
	return map[string]any{
		"session_id": sessionID,
		"state":      "completed",
		"done":       true,
		"cursor":     cursor,
		"messages":   []string{},
		"note":       asyncCompletedNote,
	}
}
