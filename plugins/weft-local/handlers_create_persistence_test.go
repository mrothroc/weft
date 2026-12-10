package weftlocal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func createRequestID(t *testing.T, p *Plugin, component string, args map[string]any) string {
	t.Helper()
	raw, err := p.HandleRequest(context.Background(), component, mustMarshal(t, args))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result.ID == "" {
		t.Fatalf("missing ID: %s", raw)
	}
	return result.ID
}

func TestCreateTaskEstimatedHoursReadBack(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	projectID := createRequestID(t, p, "projects", map[string]any{"action": "create", "name": "estimate fixture"})
	taskID := createRequestID(t, p, "tasks", map[string]any{
		"action": "create", "project_id": projectID, "name": "estimated task", "estimated_hours": 5, "priority": "high",
	})
	got, err := p.services.entity.Tasks.Get(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("separate read-back: estimated_hours=%g priority=%s status=%s", got.EstimatedHours, got.Priority, got.Status)
	if got.Priority != "high" {
		t.Errorf("positive control priority=%q, want high", got.Priority)
	}
	if got.EstimatedHours != 5 {
		t.Errorf("estimated_hours=%g, want 5", got.EstimatedHours)
	}
	if got.Status != model.TaskStatusTodo {
		t.Errorf("status=%s, want todo", got.Status)
	}
}

func TestProjectPriorityReadBack(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	id := createRequestID(t, p, "projects", map[string]any{"action": "create", "name": "priority fixture", "priority": "high"})
	got, err := p.services.entity.Projects.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("separate create read-back: priority=%s name=%q", got.Priority, got.Name)
	if got.Priority != "high" {
		t.Errorf("create priority=%q, want high", got.Priority)
	}
	if got.Name != "priority fixture" {
		t.Errorf("positive control name=%q", got.Name)
	}
	for _, args := range []map[string]any{
		{"action": "update", "project_id": id, "priority": "low"},
		{"action": "update", "project_id": id, "description": "omitted priority stays unchanged"},
	} {
		if _, err := p.HandleRequest(ctx, "projects", mustMarshal(t, args)); err != nil {
			t.Fatal(err)
		}
		got, err = p.services.entity.Projects.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("separate update read-back: priority=%s", got.Priority)
		if got.Priority != "low" {
			t.Errorf("update priority=%q, want low", got.Priority)
		}
	}
}

func TestCreateEstimatesPlanCompleteness(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	projectID := createRequestID(t, p, "projects", map[string]any{"action": "create", "name": "plan fixture"})
	release, err := p.services.entity.Releases.Create(ctx, model.CreateRelease{ProjectID: projectID, Name: "estimated release"})
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"first task", "second task"} {
		createRequestID(t, p, "tasks", map[string]any{"action": "create", "project_id": projectID, "release_id": release.ID,
			"name": title, "acceptance_criteria": "observable result", "estimated_hours": 5})
	}
	tasks, err := p.services.entity.Tasks.List(ctx, storage.TaskFilter{ReleaseID: release.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("read back %d tasks, want 2", len(tasks))
	}
	check := func() int {
		raw, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "review", "release_id": release.ID,
		}))
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Findings []pluginreview.Finding `json:"findings"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, finding := range response.Findings {
			if strings.Contains(finding.Message, "no effort estimate") {
				count++
				t.Log(finding.Message)
			}
		}
		return count
	}
	count := check()
	t.Logf("releases review: tasks=%d no-effort-estimate advisories=%d", len(tasks), count)
	if count != 0 {
		t.Error("estimated tasks still trigger no effort estimate")
	}
	// Negative control persists a missing estimate through the real update handler.
	if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action": "update", "task_id": tasks[0].ID, "estimated_hours": 0,
	})); err != nil {
		t.Fatal(err)
	}
	count = check()
	t.Logf("releases review after tasks update estimated_hours=0: no-effort-estimate advisories=%d", count)
	if count != 1 {
		t.Errorf("zero-estimate control advisories=%d, want 1", count)
	}
}
