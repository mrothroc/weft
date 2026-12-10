package tasks

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// captureSlog redirects slog output to a buffer for the duration of the
// test. The returned cleanup restores the prior default logger. Use to
// assert that an audit-trail line was emitted (audit-bypass regression).
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// stubProvenance is a deterministic CompletionProvenancePolicy used in
// these tests to drive each branch of the Complete pipeline without
// reaching into the SDLC plugin's policy.
type stubProvenance struct {
	out        ProvenanceResult
	err        error
	calls      int
	lastForce  bool
	lastTaskID string
}

func (s *stubProvenance) CheckTaskProvenance(_ context.Context, task *Task, forceBypass bool) (ProvenanceResult, error) {
	s.calls++
	s.lastForce = forceBypass
	if task != nil {
		s.lastTaskID = task.ID
	}
	return s.out, s.err
}

// seedClaimedForComplete seeds a task already claimed by the given
// agent so Complete reaches the provenance check (status precondition
// + Auth pass).
func seedClaimedForComplete(t *testing.T, store *fakeStore, agentID string) Task {
	t.Helper()
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	task := Task{
		ID:        "t-prov",
		Title:     "provenance test task",
		ProjectID: "p1",
		Status:    StatusClaimed,
		ClaimedBy: agentID,
		ClaimedAt: &now,
		UpdatedAt: now,
	}
	store.seed(task)
	return task
}

// TestComplete_NilProvenancePolicy_AllowsExisting pins the backward-compat
// contract: when no Provenance hook is wired the Complete pipeline
// behaves exactly as it did before the provenance hook was introduced.
func TestComplete_NilProvenancePolicy_AllowsExisting(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	h := buildHandler(store, nullAuthorizer{}, nil)
	// h.Provenance left nil

	res, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "agentA"})
	if err != nil {
		t.Fatalf("unexpected error with nil Provenance: %v", err)
	}
	if res.Task.Status != StatusCompleted {
		t.Errorf("status = %q, want completed", res.Task.Status)
	}
}

// TestComplete_ProvenancePolicy_OK_Allowed pins the silent-pass path:
// the policy returns OK=true; Complete proceeds and the
// policy was invoked exactly once with forceBypass=false.
func TestComplete_ProvenancePolicy_OK_Allowed(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	stub := &stubProvenance{out: ProvenanceResult{OK: true}}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.Provenance = stub

	res, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "agentA"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Task.Status != StatusCompleted {
		t.Errorf("status = %q, want completed", res.Task.Status)
	}
	if stub.calls != 1 {
		t.Errorf("policy calls = %d, want 1", stub.calls)
	}
	if stub.lastForce {
		t.Error("force=true should not have propagated without CompletionBypass")
	}
	if stub.lastTaskID != "t-prov" {
		t.Errorf("policy task ID = %q, want t-prov", stub.lastTaskID)
	}
}

// TestComplete_ProvenancePolicy_Reject_Blocks pins the rejection path:
// OK=false yields a wrapped ErrInvalid carrying the policy's Reason
// AND the lifecycle row is NOT written (no completed_at flip).
func TestComplete_ProvenancePolicy_Reject_Blocks(t *testing.T) {
	store := newFakeStore()
	original := seedClaimedForComplete(t, store, "agentA")
	stub := &stubProvenance{out: ProvenanceResult{
		OK:     false,
		Reason: "approved design evidence is missing",
	}}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.Provenance = stub

	_, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "agentA"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
	if !strings.Contains(err.Error(), "approved design evidence is missing") {
		t.Errorf("error should carry policy reason; got %q", err.Error())
	}
	// Lifecycle write was NOT executed — row stayed in StatusClaimed.
	after, _ := store.GetTask(context.Background(), "t-prov")
	if after.Status != StatusClaimed {
		t.Errorf("post-reject status = %q, want claimed (lifecycle write blocked)", after.Status)
	}
	if !after.UpdatedAt.Equal(original.UpdatedAt) {
		t.Errorf("updated_at changed despite rejection: before=%v after=%v", original.UpdatedAt, after.UpdatedAt)
	}
}

// TestComplete_CompletionBypassOption_BypassesPolicy pins the in-flight
// bypass path: WithCompletionBypass(Force:true) propagates to the
// policy as forceBypass=true.
func TestComplete_CompletionBypassOption_BypassesPolicy(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	stub := &stubProvenance{out: ProvenanceResult{OK: true}}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.Provenance = stub

	res, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "agentA"},
		WithCompletionBypass(CompletionBypass{
			Force:    true,
			Operator: "ops@example.com",
			Reason:   "deploy-window emergency bypass",
		}))
	if err != nil {
		t.Fatalf("unexpected error with bypass option: %v", err)
	}
	if res.Task.Status != StatusCompleted {
		t.Errorf("status = %q, want completed", res.Task.Status)
	}
	if !stub.lastForce {
		t.Error("force=true did not propagate from CompletionBypass context to policy")
	}
}

// TestComplete_CompletionBypassOption_AlwaysLogsAudit is the bug-(d)
// regression: when an operator passes CompletionBypass{Force:true,
// Operator, Reason}, the handler MUST emit an audit-trail slog line
// recording the bypass intent — even if the policy ultimately returns
// OK because it does not need the bypass. The bypass intent itself remains
// auditable regardless of whether the policy needed it.
func TestComplete_CompletionBypassOption_AlwaysLogsAudit(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	// Policy returns OK — the force was passed but the policy did not need it.
	stub := &stubProvenance{out: ProvenanceResult{OK: true}}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.Provenance = stub

	buf := captureSlog(t)

	if _, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "agentA"},
		WithCompletionBypass(CompletionBypass{
			Force:    true,
			Operator: "ops@example.com",
			Reason:   "rollback emergency",
		})); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "ops@example.com") {
		t.Errorf("audit log did not record bypass operator; output=%q", out)
	}
	if !strings.Contains(out, "rollback emergency") {
		t.Errorf("audit log did not record bypass reason; output=%q", out)
	}
	if !strings.Contains(out, "t-prov") {
		t.Errorf("audit log did not record task ID; output=%q", out)
	}
}

// TestComplete_NoBypass_NoAuditLog_WhenClean pins the inverse: when NO
// bypass context is set AND the policy says OK, no
// audit log is emitted (we shouldn't pollute logs for the happy path).
func TestComplete_NoBypass_NoAuditLog_WhenClean(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	stub := &stubProvenance{out: ProvenanceResult{OK: true}}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.Provenance = stub

	buf := captureSlog(t)

	if _, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "agentA"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	// Only the EnsureAgent best-effort log or similar may appear; but no
	// completion-bypass log should be emitted on the silent happy path.
	if strings.Contains(buf.String(), "task completion proceeded despite") ||
		strings.Contains(buf.String(), "task completion bypass") {
		t.Errorf("unexpected audit log on clean happy path; output=%q", buf.String())
	}
}

// TestComplete_ProvenancePolicy_Error_Surfaces pins the policy-error
// path: a non-nil error returned from the policy is wrapped and
// surfaced (not silently allowed).
func TestComplete_ProvenancePolicy_Error_Surfaces(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	stub := &stubProvenance{err: errors.New("storage down")}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.Provenance = stub

	_, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "agentA"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "storage down") {
		t.Errorf("error should carry policy error message; got %q", err.Error())
	}
}

// TestCompletionBypassOption_RoundTrip is a tight contract check on the
// bypass option shape so callers (CLI/MCP) can rely on the round-trip
// semantics: applying WithCompletionBypass(b) yields b, and no option
// yields the zero CompletionBypass (fail-closed).
func TestCompletionBypassOption_RoundTrip(t *testing.T) {
	b := CompletionBypass{Force: true, Operator: "ops", Reason: "emergency"}
	got := resolveCompleteConfig([]CompleteOption{WithCompletionBypass(b)}).bypass
	if got != b {
		t.Errorf("round-trip = %+v, want %+v", got, b)
	}

	// Zero value when no option supplied.
	empty := resolveCompleteConfig(nil).bypass
	if empty != (CompletionBypass{}) {
		t.Errorf("no option = %+v, want zero CompletionBypass", empty)
	}
}

// completionBypassCtxKey is a stray context key used ONLY by
// TestComplete_BypassIgnoredFromStrayContext to prove the migration
// removed the context-key side channel: stuffing a CompletionBypass onto
// the context must have NO effect — bypass is honored ONLY via the
// explicit WithCompletionBypass option.
type completionBypassCtxKey struct{}

// TestComplete_BypassIgnoredFromStrayContext is the fail-closed
// contract: a CompletionBypass{Force:true,...} value present on the
// context (under any key) is IGNORED. Without the explicit
// WithCompletionBypass option, force does NOT propagate to the policy and
// no bypass audit line is emitted — exactly as if no bypass were
// supplied. This pins that the deleted context-key carrier cannot be
// resurrected by a caller stashing the value on the context.
func TestComplete_BypassIgnoredFromStrayContext(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	stub := &stubProvenance{out: ProvenanceResult{OK: true}}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.Provenance = stub

	buf := captureSlog(t)

	// Stray bypass value on the context — must be ignored.
	ctx := context.WithValue(context.Background(), completionBypassCtxKey{}, CompletionBypass{
		Force:    true,
		Operator: "attacker@example.com",
		Reason:   "stray context value should be ignored",
	})

	res, err := h.Complete(ctx, "t-prov", "done", Actor{AgentID: "agentA"})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.Task.Status != StatusCompleted {
		t.Errorf("status = %q, want completed", res.Task.Status)
	}
	if stub.lastForce {
		t.Error("force=true leaked from a stray context value; bypass must come ONLY from the explicit option")
	}
	if strings.Contains(buf.String(), "attacker@example.com") ||
		strings.Contains(buf.String(), "operator bypass intent") {
		t.Errorf("stray context bypass produced an audit line; output=%q", buf.String())
	}
}

// TestComplete_ProvenancePolicy_RunsAfterAuth pins the ordering: an
// unauthorized actor should fail BEFORE the policy is consulted (so a
// stranger can't probe the policy by guessing task IDs).
func TestComplete_ProvenancePolicy_RunsAfterAuth(t *testing.T) {
	store := newFakeStore()
	seedClaimedForComplete(t, store, "agentA")
	stub := &stubProvenance{out: ProvenanceResult{OK: false, Reason: "should not be called"}}
	h := buildHandler(store, ownerAuthorizer{}, nil)
	h.Provenance = stub

	// Different agent attempts complete -> auth blocks.
	_, err := h.Complete(context.Background(), "t-prov", "done", Actor{AgentID: "stranger"})
	if err == nil {
		t.Fatal("expected auth error, got nil")
	}
	if !errors.Is(err, ErrForbidden) {
		t.Errorf("expected ErrForbidden, got %v", err)
	}
	if stub.calls != 0 {
		t.Errorf("policy was consulted before auth (calls=%d); auth must run first", stub.calls)
	}
}

// ownerAuthorizer enforces strict owner-only complete (a minimal
// version of weft-local's localAuthorizer) so the ordering test above
// has a real auth gate to hit.
type ownerAuthorizer struct{}

func (ownerAuthorizer) AuthorizeTask(_ context.Context, op Operation, actor Actor, task *Task) error {
	if op != OpComplete {
		return nil
	}
	if task.ClaimedBy != actor.AgentID {
		return ErrForbidden
	}
	return nil
}
