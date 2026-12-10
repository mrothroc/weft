package weftlocal

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func TestBootstrapWorkflowStateAndDirectUpdate(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	project := liveProjectID(t, p)
	id := liveTaskID(t, p, project, "", "design session", true)
	liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "owner"})
	svc := p.services.entity.Tasks
	if _, err := svc.LogProgress(ctx, id, "owner", 10, "claimed"); err != nil {
		t.Fatal(err)
	}
	row, err := svc.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != model.TaskStatusClaimed {
		t.Fatal("bootstrap progress changed status")
	}
	if err := svc.EnterWorkflowState(ctx, id, "owner", "", "needs_design"); err != nil {
		t.Fatalf("bootstrap entry wiring missing: %v", err)
	}
	if _, err := svc.LogProgress(ctx, id, "owner", 20, "designing"); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnterWorkflowState(ctx, id, "owner", "", "in_progress"); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("out-of-order implementation admitted: %v", err)
	}
	// A separate non-design work session proves direct update then same-state entry
	// evaluates the actual registered edge once in total.
	rel, err := p.services.entity.Releases.Create(ctx, model.CreateRelease{ProjectID: project, Name: "active", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.Create(ctx, model.CreateTask{ProjectID: project, ReleaseID: rel.ID, Title: "direct work"}, releaseAdditionFixtureApproval())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(ctx, task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	evaluator := runtimeinit.NewTaskPreconditionEvaluator(p.Store(), service.NewWorkflowProcessDefinitionLookup(p.Store(), ""))
	checks := 0
	service.WithPreconditionEvaluator(func(ctx context.Context, row *model.Task, from, to model.TaskStatus) error {
		checks++
		return evaluator(ctx, row, from, to)
	})(svc)
	if _, err := svc.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "direct update"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnterWorkflowState(ctx, task.ID, "owner", "", "in_progress"); err != nil {
		t.Fatal(err)
	}
	if checks != 1 {
		t.Fatalf("direct update plus entry evaluated %d times", checks)
	}
}
