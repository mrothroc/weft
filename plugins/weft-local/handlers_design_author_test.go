package weftlocal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

const designAuthorTestContent = "<problem_analysis>problem</problem_analysis>" +
	"<proposed_solution>solution</proposed_solution>" +
	"<implementation_plan>plan</implementation_plan>" +
	"<technical_decisions>decisions</technical_decisions>" +
	"<testing_strategy>tests</testing_strategy>" +
	"<risk_assessment>risks</risk_assessment>"

func createTaskForDesignAuthorTest(t *testing.T, p *Plugin, ctx context.Context, claimant string) *model.Task {
	t.Helper()
	project, err := p.services.entity.Projects.Create(ctx, model.CreateProject{Name: "Design author project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := p.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "Design author task",
		NeedsDesign: claimant != "",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if claimant == "" {
		return task
	}

	task, err = p.services.entity.Tasks.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusClaimed, Reason: "design author test claim", Force: true, ChangedBy: claimant, ClaimedBy: claimant})
	if err != nil {
		t.Fatalf("claim task for design: %v", err)
	}
	return task
}

func storeDesignForAuthorTest(t *testing.T, p *Plugin, ctx context.Context, taskID string, params map[string]any) {
	t.Helper()
	params["action"] = "store"
	params["task_id"] = taskID
	testfixture.DesignInput(params, designAuthorTestContent)
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, params)); err != nil {
		t.Fatalf("designs store: %v", err)
	}
}

func readDesignForAuthorTest(t *testing.T, p *Plugin, ctx context.Context, taskID string) *model.Design {
	t.Helper()
	design, err := p.store.GetDesignByTaskID(ctx, taskID)
	if err != nil {
		t.Fatalf("GetDesignByTaskID: %v", err)
	}
	return design
}

func TestDesignStoreAuthor_ExplicitAgentIDPersists(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	task := createTaskForDesignAuthorTest(t, p, ctx, "")

	storeDesignForAuthorTest(t, p, ctx, task.ID, map[string]any{"agent_id": "  agent-explicit  "})

	if got := readDesignForAuthorTest(t, p, ctx, task.ID).Author; got != "agent-explicit" {
		t.Fatalf("persisted author = %q, want trimmed explicit agent_id", got)
	}
}

func TestDesignStoreAuthor_CurrentClaimantPersistsWithoutAgentID(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	task := createTaskForDesignAuthorTest(t, p, ctx, "agent-X")

	storeDesignForAuthorTest(t, p, ctx, task.ID, map[string]any{})

	if got := readDesignForAuthorTest(t, p, ctx, task.ID).Author; got != "agent-X" {
		t.Fatalf("persisted author = %q, want current claimant %q", got, "agent-X")
	}
}

func TestDesignStoreAuthor_UnclaimedTaskWithoutAgentIDIsRefused(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	task := createTaskForDesignAuthorTest(t, p, ctx, "")

	_, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, designAuthorTestContent)))
	if err == nil {
		t.Fatal("designs store succeeded without agent_id or task claimant")
	}
	for _, remedy := range []string{"tasks action=claim", "pass agent_id explicitly"} {
		if !strings.Contains(err.Error(), remedy) {
			t.Fatalf("error %q does not name remedy %q", err, remedy)
		}
	}
	if _, getErr := p.store.GetDesignByTaskID(ctx, task.ID); !errors.Is(getErr, model.ErrNotFound) {
		t.Fatalf("GetDesignByTaskID error = %v, want ErrNotFound proving no row was created", getErr)
	}
}

func TestDesignUpdateCannotChangeAuthor(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	task := createTaskForDesignAuthorTest(t, p, ctx, "")
	storeDesignForAuthorTest(t, p, ctx, task.ID, map[string]any{"agent_id": "agent-A"})
	design := readDesignForAuthorTest(t, p, ctx, task.ID)

	updatedContent := designAuthorTestContent + "\n"
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "update", "design_id": design.ID, "author": "agent-B"}, updatedContent))); err == nil || !strings.Contains(err.Error(), `parameter "author"`) {
		t.Fatalf("expected author refusal, got %v", err)
	}
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "update", "design_id": design.ID}, updatedContent))); err != nil {
		t.Fatal(err)
	}

	updated := readDesignForAuthorTest(t, p, ctx, task.ID)
	if updated.Content != testfixture.CanonicalDesign(updatedContent) {
		t.Fatalf("content = %q, want update to persist", updated.Content)
	}
	if updated.Author != "agent-A" {
		t.Fatalf("author after update = %q, want immutable %q", updated.Author, "agent-A")
	}
}
