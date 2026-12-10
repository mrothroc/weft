package weftlocal

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestTaskListDepsAllReturnsBothDirections(t *testing.T) {
	p, ctx, projectID := newLabelsTestPlugin(t)

	rel := createRelease(t, p, ctx,
		`{"action":"create","project_id":"`+projectID+`","name":"r"}`)
	taskA := createTaskForListDeps(t, p, ctx, projectID, rel.ID, "A")
	taskB := createTaskForListDeps(t, p, ctx, projectID, rel.ID, "B")
	taskC := createTaskForListDeps(t, p, ctx, projectID, rel.ID, "C")

	addTaskDepForListDeps(t, p, ctx, taskA.ID, taskB.ID)
	addTaskDepForListDeps(t, p, ctx, taskC.ID, taskA.ID)

	all := listTaskDepsForListDeps(t, p, ctx, map[string]any{
		"action":    "list_deps",
		"task_id":   taskA.ID,
		"direction": "all",
	})
	assertTaskDepsForListDeps(t, "all", all, []taskDepEdge{
		{taskID: taskA.ID, dependsOnTaskID: taskB.ID},
		{taskID: taskC.ID, dependsOnTaskID: taskA.ID},
	})

	blockedBy := listTaskDepsForListDeps(t, p, ctx, map[string]any{
		"action":    "list_deps",
		"task_id":   taskA.ID,
		"direction": "blocked_by",
	})
	assertTaskDepsForListDeps(t, "blocked_by", blockedBy, []taskDepEdge{
		{taskID: taskA.ID, dependsOnTaskID: taskB.ID},
	})

	blocks := listTaskDepsForListDeps(t, p, ctx, map[string]any{
		"action":    "list_deps",
		"task_id":   taskA.ID,
		"direction": "blocks",
	})
	assertTaskDepsForListDeps(t, "blocks", blocks, []taskDepEdge{
		{taskID: taskC.ID, dependsOnTaskID: taskA.ID},
	})
}

type taskForListDeps struct {
	ID string `json:"id"`
}

type taskDepEdge struct {
	taskID          string
	dependsOnTaskID string
}

func createTaskForListDeps(t *testing.T, p *Plugin, ctx context.Context, projectID, releaseID, title string) taskForListDeps {
	t.Helper()
	res, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       title,
	}))
	if err != nil {
		t.Fatalf("create task %q: %v", title, err)
	}
	var task taskForListDeps
	if err := json.Unmarshal(res, &task); err != nil {
		t.Fatalf("unmarshal task %q: %v", title, err)
	}
	if task.ID == "" {
		t.Fatalf("create task %q returned empty id: %s", title, res)
	}
	return task
}

func addTaskDepForListDeps(t *testing.T, p *Plugin, ctx context.Context, taskID, dependsOnTaskID string) {
	t.Helper()
	if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action":             "add_dep",
		"task_id":            taskID,
		"depends_on_task_id": dependsOnTaskID,
	})); err != nil {
		t.Fatalf("add dependency %s -> %s: %v", taskID, dependsOnTaskID, err)
	}
}

func listTaskDepsForListDeps(t *testing.T, p *Plugin, ctx context.Context, payload map[string]any) []model.TaskDependency {
	t.Helper()
	res, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, payload))
	if err != nil {
		t.Fatalf("list task dependencies %#v: %v", payload, err)
	}
	var deps []model.TaskDependency
	if err := json.Unmarshal(res, &deps); err != nil {
		t.Fatalf("unmarshal task dependencies %#v: %v", payload, err)
	}
	return deps
}

func assertTaskDepsForListDeps(t *testing.T, label string, got []model.TaskDependency, want []taskDepEdge) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s deps length = %d, want %d; got %#v", label, len(got), len(want), got)
	}
	for _, edge := range want {
		if !hasTaskDepEdge(got, edge.taskID, edge.dependsOnTaskID) {
			t.Fatalf("%s deps missing edge task_id=%s depends_on_task_id=%s; got %#v",
				label, edge.taskID, edge.dependsOnTaskID, got)
		}
	}
}

func hasTaskDepEdge(deps []model.TaskDependency, taskID, dependsOnTaskID string) bool {
	for _, dep := range deps {
		if dep.TaskID == taskID && dep.DependsOnTaskID == dependsOnTaskID {
			return true
		}
	}
	return false
}
