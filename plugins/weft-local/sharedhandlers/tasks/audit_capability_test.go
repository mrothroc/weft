package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// The subject of this file is the classification introduced with
// ErrCapabilityUnavailable: an AuditSink whose backend has no persistence
// surface at all is NOT the operator's dropped-audit alarm, while every other
// error still is. Both directions are asserted, because a warning silenced into
// uselessness is strictly worse than a noisy one.

// unavailableAudit is a sink whose work-log surface is absent by design. It
// wraps the shared sentinel behind its own message, exactly as a real adapter
// does, so the tests exercise errors.Is unwrapping rather than equality.
type unavailableAudit struct {
	recordingAudit
	statusUnavailable bool
}

func (a *unavailableAudit) RecordStatus(ctx context.Context, taskID string, from Status, to Status, by string, reason string) error {
	_ = a.recordingAudit.RecordStatus(ctx, taskID, from, to, by, reason)
	if a.statusUnavailable {
		return fmt.Errorf("backend status-log persistence is unsupported: %w", ErrCapabilityUnavailable)
	}
	return nil
}

func (a *unavailableAudit) RecordWork(ctx context.Context, taskID, agentID, event, summary string) error {
	_ = a.recordingAudit.RecordWork(ctx, taskID, agentID, event, summary)
	return fmt.Errorf("backend work-log persistence is unsupported: %w", ErrCapabilityUnavailable)
}

// brokenAudit is a sink whose surface EXISTS and failed. This is the condition
// the warning is for, and it must survive the change.
type brokenAudit struct {
	recordingAudit
	statusBroken bool
}

func (a *brokenAudit) RecordStatus(ctx context.Context, taskID string, from Status, to Status, by string, reason string) error {
	_ = a.recordingAudit.RecordStatus(ctx, taskID, from, to, by, reason)
	if a.statusBroken {
		return errors.New("status-log insert failed: deadline exceeded")
	}
	return nil
}

func (a *brokenAudit) RecordWork(ctx context.Context, taskID, agentID, event, summary string) error {
	_ = a.recordingAudit.RecordWork(ctx, taskID, agentID, event, summary)
	return errors.New("work-log insert failed: deadline exceeded")
}

// capturedLogs holds the JSON log records emitted during one claim.
type capturedLogs struct{ buf *bytes.Buffer }

// captureLogs redirects the default logger (which the handler logs through) to
// a buffer at Debug level, so both the Warn and the Debug branch are observable.
// The previous default is restored via t.Cleanup. No test in this package calls
// t.Parallel, so swapping the process-wide default is safe here.
func captureLogs(t *testing.T) *capturedLogs {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &capturedLogs{buf: buf}
}

// find returns the records whose msg contains substr, paired with their level.
func (c *capturedLogs) find(t *testing.T, substr string) []string {
	t.Helper()
	var hits []string
	for _, line := range strings.Split(c.buf.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %q (%v)", line, err)
		}
		msg, _ := rec["msg"].(string)
		if strings.Contains(msg, substr) {
			level, _ := rec["level"].(string)
			hits = append(hits, level+" "+msg)
		}
	}
	return hits
}

func (c *capturedLogs) all() string { return c.buf.String() }

// claimOnce seeds a todo task, claims it with the supplied sink, and returns
// the captured logs. Failures to claim are fatal: an ordinary claim must
// succeed regardless of audit outcome.
func claimOnce(t *testing.T, audit AuditSink, taskID string) *capturedLogs {
	t.Helper()
	logs := captureLogs(t)
	store := newFakeStore()
	seedTodo(store, taskID)
	h := buildHandler(store, nullAuthorizer{}, audit)
	if _, err := h.Claim(context.Background(), taskID, Actor{AgentID: "agent-1"}); err != nil {
		t.Fatalf("ordinary claim must succeed despite audit outcome: %v", err)
	}
	return logs
}

// ---- direction 1: an absent-by-design capability must NOT raise the alarm ----

func TestClaim_UnavailableWorkLogCapabilityDoesNotWarn(t *testing.T) {
	logs := claimOnce(t, &unavailableAudit{}, "t-unavailable-work")

	if hits := logs.find(t, "failed to create task claim work log"); len(hits) != 0 {
		t.Fatalf("an absent-by-design work-log surface raised the dropped-audit alarm: %v\nfull log:\n%s",
			hits, logs.all())
	}
	// The fact is not discarded — it is demoted, and it says WHY.
	hits := logs.find(t, "work log not recorded: audit capability unavailable")
	if len(hits) != 1 {
		t.Fatalf("want exactly one debug record naming the unavailable capability, got %v\nfull log:\n%s",
			hits, logs.all())
	}
	if !strings.HasPrefix(hits[0], "DEBUG ") {
		t.Fatalf("unavailable-capability record must be DEBUG, got %q", hits[0])
	}
}

func TestClaim_UnavailableStatusLogCapabilityDoesNotWarn(t *testing.T) {
	logs := claimOnce(t, &unavailableAudit{statusUnavailable: true}, "t-unavailable-status")

	if hits := logs.find(t, "failed to log task claim status transition"); len(hits) != 0 {
		t.Fatalf("an absent-by-design status-log surface raised the dropped-audit alarm: %v\nfull log:\n%s",
			hits, logs.all())
	}
	hits := logs.find(t, "status transition not recorded: audit capability unavailable")
	if len(hits) != 1 || !strings.HasPrefix(hits[0], "DEBUG ") {
		t.Fatalf("want exactly one DEBUG record naming the unavailable capability, got %v\nfull log:\n%s",
			hits, logs.all())
	}
}

// The per-claim volume is the whole complaint, so assert the absence holds
// ACROSS claims rather than only on the first one. A sync.Once-shaped fix would
// pass the single-claim test above and fail this one.
func TestClaim_UnavailableCapabilityStaysQuietAcrossRepeatedClaims(t *testing.T) {
	logs := captureLogs(t)
	store := newFakeStore()
	audit := &unavailableAudit{}
	h := buildHandler(store, nullAuthorizer{}, audit)
	for i := range 3 {
		id := fmt.Sprintf("t-repeat-%d", i)
		seedTodo(store, id)
		if _, err := h.Claim(context.Background(), id, Actor{AgentID: "agent-1"}); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	if hits := logs.find(t, "failed to create task claim work log"); len(hits) != 0 {
		t.Fatalf("3 claims produced %d dropped-audit warnings for a permanent, intended absence: %v",
			len(hits), hits)
	}
	if got := len(logs.find(t, "work log not recorded: audit capability unavailable")); got != 3 {
		t.Fatalf("debug records = %d, want 3 (one per claim; the fact stays retrievable)", got)
	}
	if len(audit.workRecs) != 3 {
		t.Fatalf("sink calls = %d, want 3 — the handler must still ATTEMPT the write", len(audit.workRecs))
	}
}

// ---- direction 2: a genuine failure must STILL raise the alarm ----

func TestClaim_BrokenWorkLogStillWarns(t *testing.T) {
	logs := claimOnce(t, &brokenAudit{}, "t-broken-work")

	hits := logs.find(t, "failed to create task claim work log")
	if len(hits) != 1 {
		t.Fatalf("a genuine dropped work-log write must still warn, got %v\nfull log:\n%s",
			hits, logs.all())
	}
	if !strings.HasPrefix(hits[0], "WARN ") {
		t.Fatalf("dropped-audit alarm must be WARN, got %q", hits[0])
	}
	if hits := logs.find(t, "work log not recorded: audit capability unavailable"); len(hits) != 0 {
		t.Fatalf("a broken sink was misreported as an unavailable capability: %v", hits)
	}
}

func TestClaim_BrokenStatusLogStillWarns(t *testing.T) {
	logs := claimOnce(t, &brokenAudit{statusBroken: true}, "t-broken-status")

	hits := logs.find(t, "failed to log task claim status transition")
	if len(hits) != 1 || !strings.HasPrefix(hits[0], "WARN ") {
		t.Fatalf("a genuine dropped status write must still WARN, got %v\nfull log:\n%s",
			hits, logs.all())
	}
}

// ---- the invariant the classification must not weaken ----

// A WAIVED claim's status row is the handoff's only record. "The backend cannot
// store it" is therefore a harder failure than "the write failed", not a
// softer one, and must not inherit the unavailable-capability exemption.
func TestClaim_WaivedClaimStillHardFailsWhenAuditCapabilityUnavailable(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t-waived-unavailable")
	audit := &unavailableAudit{statusUnavailable: true}
	h := buildHandler(store, nullAuthorizer{}, audit)
	h.ClaimAuthorship = &recordingClaimAuthorshipPolicy{
		result: allowedAuthorship(ClaimAuthorshipOutcomeWaived, "audited handoff"),
	}

	_, err := h.Claim(context.Background(), "t-waived-unavailable", Actor{AgentID: "agent-1"},
		WithClaimWaiver(ClaimWaiver{Actor: "release-manager", Reason: "author unavailable"}))
	if err == nil {
		t.Fatal("a waived claim whose audit surface does not exist must not report an audited handoff")
	}
	if !strings.Contains(err.Error(), "claim was applied") || !strings.Contains(err.Error(), "audit row was not") {
		t.Fatalf("want the partial-application error, got %v", err)
	}
	if !errors.Is(err, ErrCapabilityUnavailable) {
		t.Fatalf("the hard error must carry the sink's cause for diagnosis, got %v", err)
	}
}
