package weftlocal

import (
	"context"
	"errors"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/service"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestBootstrapWiring_PreconditionEvaluatorEnforced is the WIRING proof for the
// direct-update precondition gap. It does not construct a TaskService itself:
// it drives the service instance that buildServices actually built (reached
// through the plugin), so removing the WithPreconditionEvaluator option from
// buildServices' taskOpts makes this test FAIL while the service seam itself
// stays fully intact.
//
// Scenario: a task that entered the design path, was claimed from needs_design
// without an approved design review, and is then moved to in_progress through
// the very same TaskService the bundled plugin serves `weft tasks update` with.
// The process definition's claimed -> in_progress binding
// (approved_design_if_required) must refuse it.
func TestBootstrapWiring_PreconditionEvaluatorEnforced(t *testing.T) {
	ctx := context.Background()
	p := testPlugin(t)

	projectID := liveProjectID(t, p)
	taskID := liveTaskID(t, p, projectID, "", "needs a design, never got one approved", true)

	// Claim straight from needs_design (the sanctioned design-stage claim
	// path). No approved design review exists for this task.
	raw := liveCall(t, p, "tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "bob",
	})
	_ = raw

	claimed, err := p.services.entity.Tasks.Get(ctx, taskID)
	if err != nil {
		t.Fatalf("Get after claim: %v", err)
	}
	if claimed.Status != model.TaskStatusClaimed {
		t.Fatalf("Status after design-stage claim = %q, want claimed", claimed.Status)
	}

	// This is the operator-visible defect: `weft tasks update --status
	// in_progress` on a claimed task with no approved design. It must be
	// REFUSED, and only does so if buildServices wired the evaluator.
	_, err = p.services.entity.Tasks.TransitionTask(ctx, taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "starting work"})
	if err == nil {
		t.Fatal("tasks update to in_progress on a claimed task with no approved design = nil error, want refusal (bootstrap.go must pass WithPreconditionEvaluator)")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("Transition error = %v, want model.ErrInvalid", err)
	}

	after, err := p.services.entity.Tasks.Get(ctx, taskID)
	if err != nil {
		t.Fatalf("Get after refused transition: %v", err)
	}
	if after.Status != model.TaskStatusClaimed {
		t.Fatalf("Status after refused transition = %q, want claimed (unchanged)", after.Status)
	}
}
