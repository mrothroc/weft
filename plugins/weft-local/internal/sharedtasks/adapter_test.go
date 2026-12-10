package sharedtasks_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
	"wefthq.dev/weft/plugins/weft-local/workflows"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// newTestServiceForAdapter mirrors internal/service.newTestTaskService but
// stays in the adapter package to avoid widening the service test surface.
// Returns a TaskService wired to a fresh SQLite store, plus the store
// itself for direct seeding/inspection. Uses the legacy ValidTransition
// fallback (no state machine) so the test covers the most common
// production wiring (per-project process resolution disabled).
func newTestServiceForAdapter(t *testing.T) (*pluginservice.TaskService, *sqlite.SQLiteStore) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store

	return pluginservice.NewTaskService(pluginservice.DepsFromFullStore(hostStore), pluginservice.WithCompletionDefinitions(pluginservice.NewWorkflowProcessDefinitionLookup(hostStore, ""))), store
}

// seedClaimableTask creates a project + a fresh todo-status task.
func seedClaimableTask(t *testing.T, svc *pluginservice.TaskService, store *sqlite.SQLiteStore) *model.Task {
	t.Helper()
	hostStore := store
	p, err := hostStore.CreateProject(context.Background(), model.CreateProject{Name: "Test"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := svc.Create(context.Background(), model.CreateTask{
		ProjectID: p.ID,
		Title:     "Adapter test task",
	})
	if err != nil {
		t.Fatalf("svc.Create: %v", err)
	}
	return task
}

// TestSharedHandler_Claim_HappyPath verifies the adapter wires
// TaskLifecycleStore through correctly for a claim that should succeed.
func TestSharedHandler_Claim_HappyPath(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedClaimableTask(t, svc, store)

	c := svc.SharedHandlerCollaborators()
	h := sharedtasks.New(fromCollaborators(c))

	res, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "alpha"})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if res.Task.Status != shared.StatusClaimed {
		t.Errorf("post-claim status = %q, want claimed", res.Task.Status)
	}
	if res.Task.ClaimedBy != "alpha" {
		t.Errorf("post-claim claimed_by = %q, want alpha", res.Task.ClaimedBy)
	}
}

// TestSharedHandler_Complete_OwnershipEnforced demonstrates that the local
// adapter's Authorizer rejects a complete by a non-owner.
func TestSharedHandler_Complete_OwnershipEnforced(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedClaimableTask(t, svc, store)

	// Claim as owner via the shared handler.
	c := svc.SharedHandlerCollaborators()
	h := sharedtasks.New(fromCollaborators(c))
	if _, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "owner"}); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	// Wrong agent attempts complete — must be rejected with ErrForbidden.
	_, err := h.Complete(context.Background(), task.ID, "stealing", shared.Actor{AgentID: "thief"})
	if err == nil {
		t.Fatal("expected ErrForbidden, got nil")
	}
	if !errors.Is(err, shared.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}

	// Task must remain claimed by owner with unchanged status.
	after, err := svc.Get(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.ClaimedBy != "owner" {
		t.Errorf("claimed_by = %q, want owner (unchanged)", after.ClaimedBy)
	}
	if after.Status != model.TaskStatusClaimed {
		t.Errorf("status = %q, want claimed (unchanged)", after.Status)
	}
}

// TestSharedHandler_Complete_OwnerSucceeds verifies the happy-path complete
// by the owner clears claimed_by/claimed_at and sets completed_at — the
// tri-state lifecycle write the SQLite store must honor.
func TestSharedHandler_Complete_OwnerSucceeds(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedClaimableTask(t, svc, store)

	c := svc.SharedHandlerCollaborators()
	h := sharedtasks.New(fromCollaborators(c))
	if _, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "owner"}); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	enterAdapterCheckedWork(t, svc, task.ID)
	res, err := h.Complete(context.Background(), task.ID, "done", shared.Actor{AgentID: "owner"})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.Task.Status != shared.StatusCompleted {
		t.Errorf("post-complete status = %q, want completed", res.Task.Status)
	}
	if res.Task.ClaimedBy != "" {
		t.Errorf("post-complete claimed_by should be cleared, got %q", res.Task.ClaimedBy)
	}
	if res.Task.ClaimedAt != nil {
		t.Errorf("post-complete claimed_at should be cleared (NULL), got %v", res.Task.ClaimedAt)
	}
	if res.Task.CompletedAt == nil {
		t.Error("post-complete completed_at should be set")
	}

	// Verify status transition was audited.
	after, err := svc.Get(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.Status != model.TaskStatusCompleted {
		t.Errorf("DB status = %q, want completed", after.Status)
	}
	if after.ClaimedBy != "" {
		t.Errorf("DB claimed_by = %q, want empty (cleared)", after.ClaimedBy)
	}
}

// TestSharedHandler_Claim_MissingTaskID verifies the local
// side: the shared handler refuses empty task_id with ErrInvalid, never
// silently falling through to "claim next" the way the cloud bug did.
func TestSharedHandler_Claim_MissingTaskID(t *testing.T) {
	svc, _ := newTestServiceForAdapter(t)
	c := svc.SharedHandlerCollaborators()
	h := sharedtasks.New(fromCollaborators(c))

	_, err := h.Claim(context.Background(), "", shared.Actor{AgentID: "alpha"})
	if err == nil {
		t.Fatal("expected ErrInvalid for empty task_id")
	}
	if !errors.Is(err, shared.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

// TestToModelTask_PreservesLockedBy is a regression guard for
// an audit phantom bug. The shared adapter today reads
// `t.LockedBy` from the wire-side shared.Task into model.Task; this
// test pins the round-trip so a future contributor who swaps the destination
// model for one missing the field fails immediately rather than silently
// dropping the worker-runtime lock.
func TestToModelTask_PreservesLockedBy(t *testing.T) {
	in := &shared.Task{
		ID:        "t1",
		Title:     "Locked task",
		ProjectID: "p1",
		LockedBy:  "worker-runtime-a",
	}
	out := sharedtasks.ToModelTask(in)
	if out == nil {
		t.Fatal("ToModelTask returned nil for non-nil input")
	}
	if out.LockedBy != "worker-runtime-a" {
		t.Errorf("LockedBy = %q, want worker-runtime-a", out.LockedBy)
	}
}

// TestFromModelTask_PreservesLockedBy is the inverse direction guard. Same
// rationale as TestToModelTask_PreservesLockedBy.
func TestFromModelTask_PreservesLockedBy(t *testing.T) {
	in := &model.Task{
		ID:        "t1",
		Title:     "Locked task",
		ProjectID: "p1",
		LockedBy:  "worker-runtime-b",
	}
	out := sharedtasks.FromModelTask(in)
	if out == nil {
		t.Fatal("FromModelTask returned nil for non-nil input")
	}
	if out.LockedBy != "worker-runtime-b" {
		t.Errorf("LockedBy = %q, want worker-runtime-b", out.LockedBy)
	}
}

// TestSharedHandler_Complete_RejectedWhenLockedByOtherRuntime exercises the
// localAuthorizer.AuthorizeTask LockedBy branch end-to-end. Plants a task
// claimed by an owner that ALSO carries a LockedBy held by a different
// worker runtime; attempts Complete by the owner (correct ownership) and
// expects shared.ErrForbidden because the lock is held by someone else.
// Mirrors the host pkg/handlers/tasks LockedBy guard while proving the
// local adapter's authorizer is wired through.
func TestSharedHandler_Complete_RejectedWhenLockedByOtherRuntime(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedClaimableTask(t, svc, store)

	// Claim by owner via the service (writes lifecycle columns directly).
	if _, err := svc.Claim(context.Background(), task.ID, "owner"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	current, err := store.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("GetTask after claim: %v", err)
	}
	// Set LockedBy to a different worker runtime via UpdateTaskData
	// (host UpdateTask path; data update, not lifecycle).
	lockedBy := "worker-runtime-other"
	if _, err := store.UpdateTask(context.Background(), task.ID, model.UpdateTaskData{
		LockedBy:          &lockedBy,
		ExpectedUpdatedAt: &current.UpdatedAt,
	}); err != nil {
		t.Fatalf("UpdateTask set LockedBy: %v", err)
	}

	c := svc.SharedHandlerCollaborators()
	h := sharedtasks.New(fromCollaborators(c))

	// Owner attempts complete; the LockedBy guard must fire even though
	// the actor is the legitimate claim owner.
	_, err = h.Complete(context.Background(), task.ID, "done", shared.Actor{AgentID: "owner"})
	if err == nil {
		t.Fatal("expected ErrForbidden when LockedBy held by other runtime, got nil")
	}
	if !errors.Is(err, shared.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
}

// TestSharedHandler_Complete_AllowedWhenLockedBySelf is the positive-side
// guard for the LockedBy branch: when the actor IS the lock holder
// (and the claim owner), Complete must succeed.
func TestSharedHandler_Complete_AllowedWhenLockedBySelf(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedClaimableTask(t, svc, store)

	if _, err := svc.Claim(context.Background(), task.ID, "owner"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	current, err := store.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("GetTask after claim: %v", err)
	}
	lockedBy := "owner"
	if _, err := store.UpdateTask(context.Background(), task.ID, model.UpdateTaskData{
		LockedBy:          &lockedBy,
		ExpectedUpdatedAt: &current.UpdatedAt,
	}); err != nil {
		t.Fatalf("UpdateTask set LockedBy: %v", err)
	}

	c := svc.SharedHandlerCollaborators()
	h := sharedtasks.New(fromCollaborators(c))

	enterAdapterCheckedWork(t, svc, task.ID)
	res, err := h.Complete(context.Background(), task.ID, "done", shared.Actor{AgentID: "owner"})
	if err != nil {
		t.Fatalf("Complete by lock holder must succeed, got: %v", err)
	}
	if res.Task.Status != shared.StatusCompleted {
		t.Errorf("status = %q, want completed", res.Task.Status)
	}
}

// TestLocalProcess_Resolve_PerProjectProcessName is a regression test for
// the ProcessName phantom-field bug. Without this test, the bug class could recur
// silently: per-layer round-trip tests confirm ProcessName persists in
// model/storage/entityservice, but only an end-to-end resolve test proves
// the sharedtasks adapter actually consults the per-project process at
// claim/complete time.
//
// Setup wires a real process.ProcessResolver with two bundled processes
// (software-engineering + simple-pipeline) and seeds a project with
// ProcessName="simple-pipeline". A task with Status="processing" (a state
// that exists ONLY in simple-pipeline) is then routed through the
// sharedtasks adapter's CompletionTarget. If ProcessName resolves
// correctly, simple-pipeline's `processing->done` transition wins and
// the target is "done". If ProcessName is lost (the phantom-field bug),
// the resolver falls back to the embedded default process which does
// NOT contain a "processing" state -> no legal terminal transition ->
// the adapter falls back to StatusCompleted. Asserting "done" pins the
// per-project process plumbing end-to-end.
func TestLocalProcess_Resolve_PerProjectProcessName(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store

	// Seed a project with the simple-pipeline process selected.
	proj, err := hostStore.CreateProject(ctx, model.CreateProject{
		Name:        "Pipeline Project",
		ProcessName: "simple-pipeline",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Build the resolver with bundled software-engineering + simple-pipeline
	// process definitions.
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": sdlccontract.MustRead("software-engineering"),
		"simple-pipeline":      workflows.MustRead("simple-pipeline"),
	})
	resolver, err := process.NewProcessResolver(ctx, tmpDir, provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	// Wire the sharedtasks adapter with the resolver + project store. Do
	// NOT wire TransitionCheck — that would route ValidateTransition
	// through a TaskService bypass; we want to exercise the
	// localProcess.resolve path directly via CompletionTarget, which
	// always consults the resolver.
	h := sharedtasks.New(sharedtasks.LocalDeps{
		ProjectStore:    hostStore,
		ProcessResolver: resolver,
	})

	// CompletionTarget on a task in simple-pipeline's "processing" state
	// MUST return "done" (simple-pipeline's legal processing->done
	// terminal). If ProcessName is silently dropped, the resolver returns
	// the embedded default process — which has no "processing" state, so
	// no per-process terminal is reachable and the adapter falls back to
	// StatusCompleted ("completed"), failing this assertion.
	target, err := h.Process.CompletionTarget(ctx, &shared.Task{
		ID:        "t1",
		ProjectID: proj.ID,
		Status:    shared.Status("processing"),
	})
	if err != nil {
		t.Fatalf("CompletionTarget: %v", err)
	}
	if string(target) != "done" {
		t.Errorf("CompletionTarget for processing-state task in simple-pipeline project = %q, want %q (ProcessName may be silently dropped — check projects table process_name column + scanProject + model.Project field)",
			target, "done")
	}
}

// --- PrerequisiteCheck composition tests ---

// seedNeedsDesignTask creates a project + a fresh task that is in
// needs_design status. Used by the prerequisite-policy tests below to
// model the "design-required task before primer approval" scenario.
func seedNeedsDesignTask(t *testing.T, svc *pluginservice.TaskService, store *sqlite.SQLiteStore) *model.Task {
	t.Helper()
	hostStore := store
	p, err := hostStore.CreateProject(context.Background(), model.CreateProject{Name: "Prereq Test"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := svc.Create(context.Background(), model.CreateTask{
		ProjectID:   p.ID,
		Title:       "Design-required task",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("svc.Create: %v", err)
	}
	if task.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("seed: task.Status = %q, want needs_design", task.Status)
	}
	return task
}

// TestSharedHandler_Claim_BlockedByPrerequisitePolicy is the headline
// behavioral test for the prerequisite policy: a task in needs_design
// status MUST be blocked from beginning a work session when the SDLC
// prerequisite policy is wired, even when DesignCheck is nil. The error
// must carry shared.ErrInvalid sentinel + a human-readable message
// surfacing the required primer type, so callers can render actionable
// diagnostics from a single string.
func TestSharedHandler_Claim_BlockedByPrerequisitePolicy(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedNeedsDesignTask(t, svc, store)

	// Override the collaborator-backed deps so we can wire PrerequisiteCheck
	// while leaving DesignCheck=nil — that proves the new path enforces on
	// its own, independent of the legacy DesignCheck closure.
	c := svc.SharedHandlerCollaborators()
	policy := pluginservice.NewSDLCPrerequisitePolicy()
	deps := fromCollaborators(c)
	deps.DesignCheck = nil // explicit: prove PrerequisiteCheck stands alone
	deps.PrerequisiteCheck = policy.CheckPrerequisites
	h := sharedtasks.New(deps)

	_, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "agent-blocked"})
	if err == nil {
		t.Fatal("expected ErrInvalid (prerequisite-policy block), got nil")
	}
	if !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
	if !strings.Contains(err.Error(), "required primers") {
		t.Errorf("error message missing 'required primers'; got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "design") {
		t.Errorf("error message missing primer type 'design'; got %q", err.Error())
	}

	// Task must remain in needs_design status (no half-claim).
	after, err := svc.Get(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("Get post-block: %v", err)
	}
	if after.Status != model.TaskStatusNeedsDesign {
		t.Errorf("post-block status = %q, want needs_design", after.Status)
	}
	if after.ClaimedBy != "" {
		t.Errorf("post-block claimed_by = %q, want empty (no partial claim)", after.ClaimedBy)
	}
}

// TestSharedHandler_Claim_AllowedAfterPrimerApproved is the inverse path:
// once the task transitions out of needs_design (the design-review APPROVED
// transition moves it to ready_for_implementation), the prerequisite policy
// allows the claim. The pair (blocked + allowed) proves the block-then-
// unblock arc required by the task acceptance criteria.
func TestSharedHandler_Claim_AllowedAfterPrimerApproved(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedNeedsDesignTask(t, svc, store)

	// Simulate the design-review-APPROVED transition: needs_design ->
	// ready_for_implementation. We update the status directly via the store
	// rather than driving the review pipeline (out of scope for this test).
	readyStatus := model.TaskStatusReadyForImplementation
	if _, err := store.UpdateTaskLifecycle(context.Background(), task.ID, simpleStatusPatch{status: &readyStatus, expectedUpdatedAt: &task.UpdatedAt}); err != nil {
		t.Fatalf("transition to ready_for_implementation: %v", err)
	}

	c := svc.SharedHandlerCollaborators()
	policy := pluginservice.NewSDLCPrerequisitePolicy()
	deps := fromCollaborators(c)
	deps.DesignCheck = nil
	deps.PrerequisiteCheck = policy.CheckPrerequisites
	h := sharedtasks.New(deps)

	res, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "agent-allowed"})
	if err != nil {
		t.Fatalf("Claim after primer approved should succeed, got: %v", err)
	}
	if res.Task.Status != shared.StatusClaimed {
		t.Errorf("post-claim status = %q, want claimed", res.Task.Status)
	}
	if res.Task.ClaimedBy != "agent-allowed" {
		t.Errorf("post-claim claimed_by = %q, want agent-allowed", res.Task.ClaimedBy)
	}
}

// TestSharedHandler_PrerequisiteAndDesignCheck_Compose_BothPass exercises
// the composition: when BOTH the legacy DesignCheck and the new
// PrerequisiteCheck are wired and both allow the claim, the claim
// succeeds. This guards against accidental short-circuit logic that would
// silently skip one or the other.
func TestSharedHandler_PrerequisiteAndDesignCheck_Compose_BothPass(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedClaimableTask(t, svc, store) // already in todo, both checks allow

	c := svc.SharedHandlerCollaborators()
	policy := pluginservice.NewSDLCPrerequisitePolicy()
	deps := fromCollaborators(c)
	deps.PrerequisiteCheck = policy.CheckPrerequisites
	h := sharedtasks.New(deps)

	res, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "agent-both"})
	if err != nil {
		t.Fatalf("Claim with both checks wired (both allow) should succeed, got: %v", err)
	}
	if res.Task.Status != shared.StatusClaimed {
		t.Errorf("post-claim status = %q, want claimed", res.Task.Status)
	}
}

// TestSharedHandler_PrerequisiteRejects_DesignCheckSkipped exercises the
// PrerequisiteCheck-alone path: DesignCheck is explicitly nil so the only
// thing that can veto the claim is PrerequisiteCheck. This proves the new
// code path is wired into IsClaimable and is not gated on DesignCheck
// running first.
func TestSharedHandler_PrerequisiteRejects_DesignCheckSkipped(t *testing.T) {
	svc, store := newTestServiceForAdapter(t)
	task := seedNeedsDesignTask(t, svc, store)

	c := svc.SharedHandlerCollaborators()
	policy := pluginservice.NewSDLCPrerequisitePolicy()
	deps := fromCollaborators(c)
	deps.DesignCheck = nil // explicit: only PrerequisiteCheck can veto
	deps.PrerequisiteCheck = policy.CheckPrerequisites
	h := sharedtasks.New(deps)

	_, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "agent-prereq-only"})
	if err == nil {
		t.Fatal("expected ErrInvalid from PrerequisiteCheck, got nil")
	}
	if !errors.Is(err, shared.ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
	if !strings.Contains(err.Error(), "required primers") {
		t.Errorf("error message missing 'required primers' from prerequisite path; got %q", err.Error())
	}
}

// simpleStatusPatch is a minimal TaskLifecycleUpdate used by the prereq
// tests above to drive a status-only transition via the store, without
// needing to invoke TaskService.Transition (which would trigger orchestrator
// preconditions we don't care about here).
type simpleStatusPatch struct {
	status            *model.TaskStatus
	expectedUpdatedAt *time.Time
}

func (p simpleStatusPatch) Status() *model.TaskStatus     { return p.status }
func (p simpleStatusPatch) ClaimedBy() *string            { return nil }
func (p simpleStatusPatch) AssignedTo() *string           { return nil }
func (p simpleStatusPatch) ClaimedAt() **time.Time        { return nil }
func (p simpleStatusPatch) CompletedAt() **time.Time      { return nil }
func (p simpleStatusPatch) ExpectedUpdatedAt() *time.Time { return p.expectedUpdatedAt }

func enterAdapterCheckedWork(t *testing.T, svc *pluginservice.TaskService, id string) {
	t.Helper()
	if _, err := svc.TransitionTask(t.Context(), id, pluginservice.TaskTransitionCommand{Status: model.TaskStatusInProgress}); err != nil {
		t.Fatal(err)
	}
}
