package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// evaluatorFromBindings builds a PreconditionEvaluator that walks a fixed set
// of edge-to-check-name bindings and, for approved_design_if_required,
// replicates runtimeinit.approvedDesignIfRequired's own store queries
// directly against the fenced test store. It cannot call
// runtimeinit.NewPreconditionRegistry from this package: runtimeinit already
// imports service (verified via go list -deps), so service ->
// runtimeinit would be an import cycle. This is the same constraint the
// design's problem analysis records, and it is why the production evaluator
// must be built at a construction site outside this package (bootstrap.go),
// not inside a service _test.go file. The check logic replicated here is the
// same fail-closed status history and canonical approval resolver approvedDesignIfRequired
// performs, exercised against the real store rather than a mock, so the test
// still proves the fail-closed behavior the design specifies.
func evaluatorFromBindings(t *testing.T, store *pluginsqlite.SQLiteStore, bindings []process.PreconditionBinding) PreconditionEvaluator {
	t.Helper()
	return func(ctx context.Context, task *model.Task, fromStatus, toStatus model.TaskStatus) error {
		names := MatchingPreconditionChecks(bindings, string(fromStatus), string(toStatus))
		for _, name := range names {
			if name != "approved_design_if_required" {
				continue
			}
			transitions, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
			if err != nil {
				return err
			}
			enteredDesign := false
			for _, tr := range transitions {
				if tr.ToStatus == string(model.TaskStatusNeedsDesign) {
					enteredDesign = true
					break
				}
			}
			if !enteredDesign {
				continue
			}
			approval, err := designapproval.ResolveCurrent(ctx, designapproval.PortsFromStore(store), task.ID)
			if err != nil {
				return err
			}
			if !approval.ApprovalValid {
				return fmt.Errorf("task %s entered the design path but has no approved design review: %w", task.ID, model.ErrInvalid)
			}
		}
		return nil
	}
}

// newAC3Task builds a store, a project, and a task with NeedsDesign=true
// claimed directly from needs_design (the sanctioned design-stage claim
// path, TaskService.Claim -- see TestAC5a) with no design clear and no
// approved design review ever recorded. It returns a TaskService wired with
// an evaluator using the given bindings, and the claimed task, both ready
// for a claimed -> in_progress attempt.
func newAC3Task(t *testing.T, bindings []process.PreconditionBinding) (*TaskService, *model.Task) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "AC3 project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	svc := NewTaskService(DepsFromFullStore(store), WithPreconditionEvaluator(evaluatorFromBindings(t, store, bindings)))

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "needs a design, never got one approved",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if task.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("Status after create with NeedsDesign = %q, want needs_design", task.Status)
	}

	// Claim directly from needs_design: no design clear, no approved design
	// review. This is the real-world scenario the defect describes -- a task
	// that genuinely needed design work, was claimed at the design stage, and
	// must not be allowed to reach in_progress without an approved review.
	claimed, _, err := svc.claimThroughSharedHandler(ctx, task.ID, "bob", ClaimWaiver{})
	if err != nil {
		t.Fatalf("Claim needs_design->claimed: %v", err)
	}
	if claimed.Status != model.TaskStatusClaimed {
		t.Fatalf("Status after needs_design->claimed = %q, want claimed", claimed.Status)
	}
	return svc, claimed
}

// TestAC3_ClaimedToInProgressWithoutApprovedDesign_MustBeRefused pins AC3: a
// CLAIMED task that entered needs_design but has no approved design review
// must be REFUSED when moved to in_progress through the direct UPDATE path
// (TaskService.Transition), not just at the dispatch edge. The task reaches
// claimed by the sanctioned design-stage claim (needs_design -> claimed,
// proven permitted by TestAC5a), not by an audited design clear -- a design
// clear asserts no design is required, which would conflate two different
// semantics with the refusal this test proves.
func TestAC3_ClaimedToInProgressWithoutApprovedDesign_MustBeRefused(t *testing.T) {
	ctx := context.Background()
	bindings := []process.PreconditionBinding{
		{From: "claimed", To: "in_progress", Check: "approved_design_if_required"},
	}
	svc, task := newAC3Task(t, bindings)

	_, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "starting work"})
	if err == nil {
		t.Fatal("Transition claimed->in_progress with no approved design review = nil error, want refusal (AC3)")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("Transition claimed->in_progress error = %v, want model.ErrInvalid", err)
	}

	got, getErr := svc.Get(ctx, task.ID)
	if getErr != nil {
		t.Fatalf("Get after refused transition: %v", getErr)
	}
	if got.Status != model.TaskStatusClaimed {
		t.Fatalf("Status after refused transition = %q, want claimed (unchanged)", got.Status)
	}
}

// TestAC6_Force_BypassesPreconditionEvaluator pins the real AC6 guarantee:
// with a WIRED evaluator that would otherwise refuse the transition (the
// same setup as TestAC3), supplying TaskTransitionCommand.Force must let claimed ->
// in_progress succeed anyway. The existing interchange-import tests cited
// for AC6 never wire an evaluator, so they do not by themselves prove a wired
// evaluator is skipped under force; this test proves that directly against
// TaskService.
func TestAC6_Force_BypassesPreconditionEvaluator(t *testing.T) {
	ctx := context.Background()
	bindings := []process.PreconditionBinding{
		{From: "claimed", To: "in_progress", Check: "approved_design_if_required"},
	}
	svc, task := newAC3Task(t, bindings)

	// Sanity check: without force, the same wired evaluator refuses this
	// transition (mirrors TestAC3).
	if _, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "starting work without force"}); err == nil {
		t.Fatal("Transition claimed->in_progress without force = nil error, want refusal")
	}

	// With force, the same transition on the same task must succeed: force
	// bypasses the new evaluation because the call sits after the existing
	// force short-circuit in checkTransitionPreconditions.
	got, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "forced replay", Force: true})
	if err != nil {
		t.Fatalf("Transition claimed->in_progress with TaskTransitionCommand.Force = %v, want nil (AC6: force bypasses precondition evaluation)", err)
	}
	if got.Status != model.TaskStatusInProgress {
		t.Fatalf("Status after forced transition = %q, want in_progress", got.Status)
	}
}

// TestAC5a_NeedsDesignToClaimed_StaysPermitted pins AC5(a): the design-stage
// claim (needs_design -> claimed) must remain permitted with the precondition
// evaluator WIRED, because the real software-engineering.yaml binding set
// (sdlc-contract/workflows/software-engineering.yaml:126) puts
// approved_design_if_required on {claimed -> in_progress} only; it is bound
// to no edge leaving needs_design. A task with NeedsDesign=true and NO
// approved design review must still be claimable directly from needs_design.
// This is the regression guard for the previously-established design-stage
// claim behavior; unlike TestAC3, this case reaches claimed directly from
// needs_design and does not pass through todo, so it exercises the edge
// AC3 does not cover.
func TestAC5a_NeedsDesignToClaimed_StaysPermitted(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "AC5a project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	// The software-engineering.yaml precondition bindings on these three
	// edges. needs_design -> design_ready and needs_design -> todo carry none.
	bindings := []process.PreconditionBinding{
		{From: "todo", To: "claimed", Check: "release_in_progress"},
		{From: "ready_for_implementation", To: "claimed", Check: "release_in_progress"},
		{From: "claimed", To: "in_progress", Check: "approved_design_if_required"},
		{From: "claimed", To: "in_progress", Check: "release_in_progress"},
	}
	svc := NewTaskService(DepsFromFullStore(store), WithPreconditionEvaluator(evaluatorFromBindings(t, store, bindings)))

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "design stage claim, no approved design yet",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if task.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("Status after create with NeedsDesign = %q, want needs_design", task.Status)
	}

	// No design-clear, no approved design review anywhere for this task. The
	// sanctioned design-stage claim path is TaskService.Claim (not Transition;
	// checkDesignClearGuard is specific to Transition/TransitionAndClearClaim
	// and intentionally does not gate Claim -- see task_claim_shared.go
	// checkClaimTransition, which calls checkTransition directly). If
	// approved_design_if_required were (wrongly) evaluated on this edge via the
	// wired PreconditionEvaluator, Claim would still have to surface that
	// refusal for AC5a to matter; it must not, because the binding set has no
	// entry for this edge.
	got5a, _, err := svc.claimThroughSharedHandler(ctx, task.ID, "carol", ClaimWaiver{})
	if err != nil {
		t.Fatalf("Claim needs_design->claimed with evaluator wired = %v, want nil (AC5a: design-stage claim must stay permitted)", err)
	}
	if got5a.Status != model.TaskStatusClaimed {
		t.Fatalf("Status after needs_design->claimed = %q, want claimed", got5a.Status)
	}
}
