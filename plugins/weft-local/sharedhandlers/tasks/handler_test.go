package tasks

import (
	"context"
	"errors"
	"testing"
	"time"
)

// nullAuthorizer is permissive on tenant scope but DELEGATES ownership
// enforcement to the shared StrictOwnerAuthorizer so the handler's ownership
// guarantee is exercised end-to-end. Local mode in production layers
// canOverrideClaimOwner + checkCompletionLock on top via a custom
// authorizer (see plugins/weft-local/internal/sharedtasks adapter).
type nullAuthorizer struct{}

func (nullAuthorizer) AuthorizeTask(ctx context.Context, op Operation, actor Actor, task *Task) error {
	return StrictOwnerAuthorizer{}.AuthorizeTask(ctx, op, actor, task)
}

// tenantAuthorizer mirrors cloud mode (rejects mismatched tenant AND
// enforces strict ownership).
type tenantAuthorizer struct{ expect string }

func (a tenantAuthorizer) AuthorizeTask(ctx context.Context, op Operation, actor Actor, task *Task) error {
	if actor.TenantID != a.expect {
		return ErrForbidden
	}
	return StrictOwnerAuthorizer{}.AuthorizeTask(ctx, op, actor, task)
}

// staticProcess accepts any transition under the default SDLC shape. Used by
// handler tests to isolate handler-layer behavior from per-project process
// logic; production wiring uses adapter-specific resolvers.
type staticProcess struct{ DefaultProcessResolver }

// recordingAudit captures calls so we can assert audit fired.
type recordingAudit struct {
	statusRecs    []string
	statusReasons []string
	workRecs      []string
}

func (a *recordingAudit) RecordStatus(ctx context.Context, taskID string, from Status, to Status, by string, reason string) error {
	a.statusRecs = append(a.statusRecs, string(from)+"->"+string(to)+":"+by)
	a.statusReasons = append(a.statusReasons, reason)
	return nil
}
func (a *recordingAudit) RecordWork(ctx context.Context, taskID, agentID, event, summary string) error {
	a.workRecs = append(a.workRecs, event+":"+agentID)
	return nil
}

// noopAgents satisfies AgentSink without doing anything.
type noopAgents struct{}

func (noopAgents) EnsureAgent(ctx context.Context, agentID string) error        { return nil }
func (noopAgents) IncrementCompleted(ctx context.Context, agentID string) error { return nil }

// fixedTime returns a deterministic clock for assertion stability.
func fixedTime(t time.Time) func() time.Time { return func() time.Time { return t } }

func buildHandler(store TaskStore, auth Authorizer, audit AuditSink) *Handler {
	return &Handler{
		Store:   store,
		Auth:    auth,
		Process: staticProcess{},
		Audit:   audit,
		Agents:  noopAgents{},
		Now:     fixedTime(time.Date(2026, 5, 22, 15, 0, 0, 0, time.UTC)),
	}
}

// seedTodo creates a basic todo task in the store and returns its handle.
func seedTodo(s *fakeStore, id string) Task {
	t := Task{
		ID:        id,
		Title:     "Test task",
		ProjectID: "p1",
		Status:    StatusTodo,
		UpdatedAt: time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC),
	}
	s.seed(t)
	return t
}

// ====== Claim equivalence tests =====================================

func TestClaim_HappyPath_LocalMode(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	audit := &recordingAudit{}
	h := buildHandler(store, nullAuthorizer{}, audit)

	res, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentA"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Task.Status != StatusClaimed {
		t.Errorf("status: got %q, want claimed", res.Task.Status)
	}
	if res.Task.ClaimedBy != "agentA" {
		t.Errorf("claimed_by: got %q, want agentA", res.Task.ClaimedBy)
	}
	if res.PreviousStatus != StatusTodo {
		t.Errorf("previous_status: got %q, want todo", res.PreviousStatus)
	}
	if len(audit.statusRecs) != 1 || audit.statusRecs[0] != "todo->claimed:agentA" {
		t.Errorf("audit status: %v", audit.statusRecs)
	}
}

func TestClaim_HappyPath_CloudMode(t *testing.T) {
	// Same scenario, cloud-shaped authorizer + tenant-bearing actor.
	store := newFakeStore()
	seedTodo(store, "t1")
	audit := &recordingAudit{}
	h := buildHandler(store, tenantAuthorizer{expect: "tenant-1"}, audit)

	res, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentA", TenantID: "tenant-1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Task.Status != StatusClaimed {
		t.Errorf("status: got %q, want claimed", res.Task.Status)
	}
	if res.Task.ClaimedBy != "agentA" {
		t.Errorf("claimed_by: got %q, want agentA", res.Task.ClaimedBy)
	}
}

func TestClaim_MissingTaskID(t *testing.T) {
	// Cloud previously read only task_id (not id alias) and silently
	// claimed next task. Shared handler requires the caller to normalize
	// args BEFORE call — and the empty-string case is hard invalid rather
	// than "claim next".
	store := newFakeStore()
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Claim(context.Background(), "", Actor{AgentID: "agentA"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestClaim_MissingAgentID(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Claim(context.Background(), "t1", Actor{AgentID: ""})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestClaim_AlreadyClaimed(t *testing.T) {
	store := newFakeStore()
	t1 := seedTodo(store, "t1")
	t1.Status = StatusClaimed
	t1.ClaimedBy = "agentX"
	store.seed(t1)
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentA"})
	if err == nil || !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
}

func TestClaim_UnauthorizedTenant_CloudMode(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	h := buildHandler(store, tenantAuthorizer{expect: "tenant-1"}, nil)

	_, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentA", TenantID: "tenant-OTHER"})
	if err == nil || !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
}

func TestClaim_NotFound(t *testing.T) {
	store := newFakeStore()
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Claim(context.Background(), "missing", Actor{AgentID: "agentA"})
	if err == nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// ====== Complete equivalence tests =====================================

func TestComplete_HappyPath(t *testing.T) {
	store := newFakeStore()
	t1 := seedTodo(store, "t1")
	t1.Status = StatusInProgress
	t1.ClaimedBy = "agentA"
	store.seed(t1)
	audit := &recordingAudit{}
	h := buildHandler(store, nullAuthorizer{}, audit)

	res, err := h.Complete(context.Background(), "t1", "did the work", Actor{AgentID: "agentA"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Task.Status != StatusCompleted {
		t.Errorf("status: got %q, want completed", res.Task.Status)
	}
	if res.Task.ClaimedBy != "" {
		t.Errorf("claimed_by: should be cleared, got %q", res.Task.ClaimedBy)
	}
	if res.Task.CompletedAt == nil {
		t.Errorf("completed_at should be set")
	}
	// Completion history moved into the lifecycle transaction. The old sink
	// assertion encoded the separate-write defect; no second status row is legal.
	if len(audit.statusRecs) != 0 || len(store.history) != 1 || store.history[0].ChangedBy != "agentA" || *store.history[0].ChangeReason != "did the work" {
		t.Errorf("atomic audit: history=%v separate writes=%v", store.history, audit.statusRecs)
	}
}

// Cloud previously did NOT enforce owner because CompleteTaskParams has
// no AgentID. Shared handler enforces here regardless of backend —
// proven by this test.
func TestComplete_WrongAgent_Blocked(t *testing.T) {
	store := newFakeStore()
	t1 := seedTodo(store, "t1")
	t1.Status = StatusInProgress
	t1.ClaimedBy = "agentOWNER"
	store.seed(t1)
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Complete(context.Background(), "t1", "trying to steal", Actor{AgentID: "agentTHIEF"})
	if err == nil {
		t.Fatalf("expected ErrForbidden, got nil")
	}
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
	// Verify the row was NOT modified
	after, _ := store.GetTask(context.Background(), "t1")
	if after.Status != StatusInProgress {
		t.Errorf("status should be unchanged: got %q", after.Status)
	}
	if after.ClaimedBy != "agentOWNER" {
		t.Errorf("claimed_by should be unchanged: got %q", after.ClaimedBy)
	}
}

func TestComplete_NotClaimed_Blocked(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1") // status=todo
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Complete(context.Background(), "t1", "summary", Actor{AgentID: "agentA"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid (cannot complete from todo), got %v", err)
	}
}

func TestComplete_MissingSummary(t *testing.T) {
	store := newFakeStore()
	t1 := seedTodo(store, "t1")
	t1.Status = StatusInProgress
	t1.ClaimedBy = "agentA"
	store.seed(t1)
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Complete(context.Background(), "t1", "", Actor{AgentID: "agentA"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

// ====== TOCTOU / OCC race test ===================================
//
// This is the test that proves the OCC concern: a competing concurrent
// write between GetTask and UpdateLifecycle MUST be caught by OCC. The
// shared handler always passes ExpectedUpdatedAt = current.UpdatedAt; the
// adapter MUST honor it. Without OCC, the second writer would silently
// clobber the first.
//
// We simulate a racing write that does NOT change claimed_by — e.g. a
// concurrent log_progress that bumps the row's updated_at. The handler's
// ownership check still passes (claimed_by unchanged), but the OCC must
// then fire on UpdateLifecycle.
func TestComplete_OCC_RejectsRacingWrite(t *testing.T) {
	// Simulate a cloud-mode eventually-consistent read where GetTask
	// returns the row's snapshot from BEFORE a recent write (e.g. an
	// out-of-band log_progress fired ~50ms ago and BigQuery hasn't
	// caught up). The handler captures the stale UpdatedAt and passes
	// it as ExpectedUpdatedAt to UpdateLifecycle, which is strongly
	// consistent for the OCC predicate and MUST hit ErrConflict.
	store := newFakeStore()
	t1 := seedTodo(store, "t1")
	t1.Status = StatusInProgress
	t1.ClaimedBy = "agentA"
	store.seed(t1)

	// Apply a fresh write that bumps the live updated_at while leaving
	// previousRows pointing at the older snapshot. This is what the
	// store's "GetTask returns the lagging copy" mode simulates.
	if _, err := store.UpdateLifecycle(context.Background(), "t1", LifecyclePatch{}); err != nil {
		t.Fatalf("seed bump: %v", err)
	}
	// Now switch GetTask to return the stale snapshot.
	store.simulateEventualConsistency = true

	h := buildHandler(store, nullAuthorizer{}, nil)
	_, err := h.Complete(context.Background(), "t1", "done", Actor{AgentID: "agentA"})
	if err == nil || !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict (OCC) under eventually-consistent read, got %v", err)
	}
}

// TestComplete_OwnershipCheck_BeatsBackendDrop demonstrates that the
// cloud divergence is closed by construction in the shared handler:
// even if the underlying store silently drops claimed_by (cloud's
// earlier broken CompleteTask behavior), the handler's owner check at
// the Go layer fires first.
func TestComplete_OwnershipCheck_BeatsBackendDrop(t *testing.T) {
	store := newFakeStore()
	store.simulateClaimedByDrop = true // simulate cloud's broken CompleteTask
	t1 := seedTodo(store, "t1")
	t1.Status = StatusInProgress
	t1.ClaimedBy = "agentOWNER"
	store.seed(t1)
	h := buildHandler(store, nullAuthorizer{}, nil)

	_, err := h.Complete(context.Background(), "t1", "stealing", Actor{AgentID: "agentTHIEF"})
	if err == nil || !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden (handler-layer owner check fires before backend), got %v", err)
	}
	// Row must be unchanged
	row, _ := store.GetTask(context.Background(), "t1")
	if row.Status != StatusInProgress || row.ClaimedBy != "agentOWNER" {
		t.Errorf("row should be unchanged after rejected complete; got status=%q claimed_by=%q", row.Status, row.ClaimedBy)
	}
}

// ====== Equivalence: same input -> same outcome across backends ===
//
// Identical handler logic against two adapters must yield identical
// outcomes. We run claim+complete sequentially on a "local" store and a
// "cloud" store and assert the final row shapes match. The cloud store
// has simulateEventualConsistency=false here because the cloud BFF
// adapter on the real production path uses expected_updated_at OCC on
// the data-service /lifecycle endpoint, which is strongly consistent at
// the BigQuery row-by-row level for this pattern (write-then-read on
// same row).
func TestEquivalence_ClaimThenComplete(t *testing.T) {
	scenarios := []struct {
		name  string
		store *fakeStore
		auth  Authorizer
		actor Actor
	}{
		{"local_mode", newFakeStore(), nullAuthorizer{}, Actor{AgentID: "agentA"}},
		{"cloud_mode", newFakeStore(), tenantAuthorizer{expect: "tenant-1"}, Actor{AgentID: "agentA", TenantID: "tenant-1"}},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			seedTodo(sc.store, "t1")
			h := buildHandler(sc.store, sc.auth, &recordingAudit{})

			claim, err := h.Claim(context.Background(), "t1", sc.actor)
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			if claim.Task.Status != StatusClaimed {
				t.Errorf("post-claim status: %q", claim.Task.Status)
			}

			// Progress logging preserves claimed status; implementation entry uses
			// a guarded transition. For this equivalence test's complete path,
			// the claimed status is also valid for completion.
			done, err := h.Complete(context.Background(), "t1", "ok", sc.actor)
			if err != nil {
				t.Fatalf("complete: %v", err)
			}
			if done.Task.Status != StatusCompleted {
				t.Errorf("post-complete status: %q", done.Task.Status)
			}
			if done.Task.ClaimedBy != "" {
				t.Errorf("post-complete claimed_by should be cleared: %q", done.Task.ClaimedBy)
			}
			if done.Task.CompletedAt == nil {
				t.Errorf("post-complete completed_at should be set")
			}
		})
	}
}
