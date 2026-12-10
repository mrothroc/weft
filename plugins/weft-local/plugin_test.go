package weftlocal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/daemonproto"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// testPlugin creates a Plugin backed by a temporary SQLite database file.
func testPlugin(t *testing.T) *Plugin {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating store: %v", err)
	}
	p, err := New("", WithStore(store))
	if err != nil {
		t.Fatalf("creating plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// mustMarshal marshals v to json.RawMessage, failing the test on error.
func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

func TestWeftLocalToolDispatch(t *testing.T) {
	t.Run("projects_create_get_list", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create a project.
		result, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action":      "create",
			"name":        "Test Project",
			"description": "A test project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}

		var created struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(result, &created); err != nil {
			t.Fatalf("unmarshal created project: %v", err)
		}
		if created.Name != "Test Project" {
			t.Errorf("expected name %q, got %q", "Test Project", created.Name)
		}
		if created.ID == "" {
			t.Fatal("expected non-empty project ID")
		}

		// Get the project.
		result, err = p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     created.ID,
		}))
		if err != nil {
			t.Fatalf("get project: %v", err)
		}
		var got struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(result, &got); err != nil {
			t.Fatalf("unmarshal get project: %v", err)
		}
		if got.ID != created.ID {
			t.Errorf("expected ID %q, got %q", created.ID, got.ID)
		}

		// List projects.
		result, err = p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "list",
		}))
		if err != nil {
			t.Fatalf("list projects: %v", err)
		}
		var listResult struct {
			Items []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"items"`
		}
		if err := json.Unmarshal(result, &listResult); err != nil {
			t.Fatalf("unmarshal list projects: %v", err)
		}
		if len(listResult.Items) != 1 {
			t.Errorf("expected 1 project, got %d", len(listResult.Items))
		}
	})

	t.Run("tasks_create_get_list", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create a project first (tasks require project_id).
		projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create",
			"name":   "Task Project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		var proj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(projResult, &proj); err != nil {
			t.Fatalf("unmarshal project: %v", err)
		}

		// Create a task.
		result, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action":     "create",
			"project_id": proj.ID,
			"name":       "Test Task",
			"priority":   "high",
		}))
		if err != nil {
			t.Fatalf("create task: %v", err)
		}
		var task struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			Priority string `json:"priority"`
			Status   string `json:"status"`
		}
		if err := json.Unmarshal(result, &task); err != nil {
			t.Fatalf("unmarshal task: %v", err)
		}
		if task.Title != "Test Task" {
			t.Errorf("expected title %q, got %q", "Test Task", task.Title)
		}
		if task.Priority != "high" {
			t.Errorf("expected priority %q, got %q", "high", task.Priority)
		}
		if task.Status != "todo" {
			t.Errorf("expected status %q, got %q", "todo", task.Status)
		}

		// Get the task.
		result, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     task.ID,
		}))
		if err != nil {
			t.Fatalf("get task: %v", err)
		}
		var gotTask struct {
			ID    string `json:"id"`
			Title string `json:"name"`
		}
		if err := json.Unmarshal(result, &gotTask); err != nil {
			t.Fatalf("unmarshal get task: %v", err)
		}
		if gotTask.ID != task.ID {
			t.Errorf("expected ID %q, got %q", task.ID, gotTask.ID)
		}

		// List tasks.
		result, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action":     "list",
			"project_id": proj.ID,
		}))
		if err != nil {
			t.Fatalf("list tasks: %v", err)
		}
		var taskList struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(result, &taskList); err != nil {
			t.Fatalf("unmarshal list tasks: %v", err)
		}
		if len(taskList.Items) != 1 {
			t.Errorf("expected 1 task, got %d", len(taskList.Items))
		}
	})

	t.Run("releases_create_get_list", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create a project first.
		projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create",
			"name":   "Release Project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		var proj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(projResult, &proj); err != nil {
			t.Fatalf("unmarshal project: %v", err)
		}

		// Create a release.
		result, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action":     "create",
			"project_id": proj.ID,
			"name":       "v1.0.0",
		}))
		if err != nil {
			t.Fatalf("create release: %v", err)
		}
		var release struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(result, &release); err != nil {
			t.Fatalf("unmarshal release: %v", err)
		}
		if release.Name != "v1.0.0" {
			t.Errorf("expected name %q, got %q", "v1.0.0", release.Name)
		}

		// Get the release.
		result, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     release.ID,
		}))
		if err != nil {
			t.Fatalf("get release: %v", err)
		}
		var gotRelease struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(result, &gotRelease); err != nil {
			t.Fatalf("unmarshal get release: %v", err)
		}
		if gotRelease.ID != release.ID {
			t.Errorf("expected ID %q, got %q", release.ID, gotRelease.ID)
		}

		// List releases.
		result, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action":     "list",
			"project_id": proj.ID,
		}))
		if err != nil {
			t.Fatalf("list releases: %v", err)
		}
		var releaseList struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(result, &releaseList); err != nil {
			t.Fatalf("unmarshal list releases: %v", err)
		}
		if len(releaseList.Items) != 1 {
			t.Errorf("expected 1 release, got %d", len(releaseList.Items))
		}
	})

	t.Run("task_claim_progress_complete", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create project and task.
		projResult, _ := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create", "name": "Workflow Project",
		}))
		var proj struct {
			ID string `json:"id"`
		}
		json.Unmarshal(projResult, &proj)

		taskResult, _ := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "create", "project_id": proj.ID, "name": "Workflow Task",
		}))
		var task struct {
			ID string `json:"id"`
		}
		json.Unmarshal(taskResult, &task)

		// Claim.
		result, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "claim", "id": task.ID, "agent_id": "test-agent",
		}))
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		var claimed struct {
			Status string `json:"status"`
		}
		json.Unmarshal(result, &claimed)
		if claimed.Status != "claimed" {
			t.Errorf("expected status %q after claim, got %q", "claimed", claimed.Status)
		}

		// Log progress.
		result, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "log_progress", "id": task.ID, "agent_id": "test-agent", "percentage": 50,
		}))
		if err != nil {
			t.Fatalf("log_progress: %v", err)
		}
		var progressed struct {
			Status string `json:"status"`
		}
		json.Unmarshal(result, &progressed)
		if progressed.Status != "claimed" {
			t.Errorf("expected status %q after progress, got %q", "claimed", progressed.Status)
		}

		// Complete.
		enterPluginCheckedWork(t, p, task.ID)
		result, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "complete", "id": task.ID, "agent_id": "test-agent", "summary": "done",
		}))
		if err != nil {
			t.Fatalf("complete: %v", err)
		}
		var completed struct {
			Status string `json:"status"`
		}
		json.Unmarshal(result, &completed)
		if completed.Status != "completed" {
			t.Errorf("expected status %q after complete, got %q", "completed", completed.Status)
		}
	})

	t.Run("task_claim_requires_release_in_progress", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create", "name": "Release Gate Project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		var proj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(projResult, &proj); err != nil {
			t.Fatalf("unmarshal project: %v", err)
		}

		relResult, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "create", "project_id": proj.ID, "name": "v1",
		}))
		if err != nil {
			t.Fatalf("create release: %v", err)
		}
		var rel struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(relResult, &rel); err != nil {
			t.Fatalf("unmarshal release: %v", err)
		}

		taskResult, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "create", "project_id": proj.ID, "release_id": rel.ID, "name": "Release gated task",
		}))
		if err != nil {
			t.Fatalf("create task: %v", err)
		}
		var task struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(taskResult, &task); err != nil {
			t.Fatalf("unmarshal task: %v", err)
		}

		_, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "claim", "id": task.ID, "agent_id": "test-agent",
		}))
		if err == nil {
			t.Fatal("claim on planned release succeeded, want release_in_progress rejection")
		}
		if !strings.Contains(err.Error(), "release "+rel.ID+" is still in \"planned\"") {
			t.Fatalf("claim error = %v, want planned release rejection", err)
		}

		if _, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "update", "id": rel.ID, "status": "in_progress",
		})); err != nil {
			t.Fatalf("flip release to in_progress: %v", err)
		}
		claimedResult, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "claim", "id": task.ID, "agent_id": "test-agent",
		}))
		if err != nil {
			t.Fatalf("claim after release in_progress: %v", err)
		}
		var claimed struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(claimedResult, &claimed); err != nil {
			t.Fatalf("unmarshal claimed task: %v", err)
		}
		if claimed.Status != "claimed" {
			t.Fatalf("status after claim = %q, want claimed", claimed.Status)
		}
	})

	t.Run("error_invalid_action", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		_, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "nonexistent",
		}))
		if err == nil {
			t.Fatal("expected error for invalid action")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "NOT_FOUND" {
			t.Errorf("expected code NOT_FOUND, got %q", pe.Code)
		}
	})

	t.Run("error_missing_action", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		_, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"name": "no action",
		}))
		if err == nil {
			t.Fatal("expected error for missing action")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "INVALID_PARAMS" {
			t.Errorf("expected code INVALID_PARAMS, got %q", pe.Code)
		}
	})

	t.Run("error_missing_required_fields", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create project without name.
		_, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create",
		}))
		if err == nil {
			t.Fatal("expected error for missing name")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "INVALID_PARAMS" {
			t.Errorf("expected code INVALID_PARAMS, got %q", pe.Code)
		}

		// Get project without ID.
		_, err = p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "get",
		}))
		if err == nil {
			t.Fatal("expected error for missing id")
		}
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "INVALID_PARAMS" {
			t.Errorf("expected code INVALID_PARAMS, got %q", pe.Code)
		}
	})

	t.Run("error_not_found", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		_, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     "nonexistent-id",
		}))
		if err == nil {
			t.Fatal("expected error for nonexistent project")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "NOT_FOUND" {
			t.Errorf("expected code NOT_FOUND, got %q", pe.Code)
		}
	})

	t.Run("epics_create_get_list_update_delete", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create a project first (epics require project_id).
		projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create",
			"name":   "Epic Project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		var proj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(projResult, &proj); err != nil {
			t.Fatalf("unmarshal project: %v", err)
		}

		// Create an epic.
		result, err := p.HandleRequest(ctx, "epics", mustMarshal(t, map[string]any{
			"action":     "create",
			"project_id": proj.ID,
			"name":       "Test Epic",
			"priority":   3,
		}))
		if err != nil {
			t.Fatalf("create epic: %v", err)
		}
		var epic struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Priority int    `json:"priority"`
			Status   string `json:"status"`
		}
		if err := json.Unmarshal(result, &epic); err != nil {
			t.Fatalf("unmarshal epic: %v", err)
		}
		if epic.Name != "Test Epic" {
			t.Errorf("expected name %q, got %q", "Test Epic", epic.Name)
		}
		if epic.Priority != 3 {
			t.Errorf("expected priority 3, got %d", epic.Priority)
		}
		if epic.ID == "" {
			t.Fatal("expected non-empty epic ID")
		}

		// Get the epic.
		result, err = p.HandleRequest(ctx, "epics", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     epic.ID,
		}))
		if err != nil {
			t.Fatalf("get epic: %v", err)
		}
		var gotEpic struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(result, &gotEpic); err != nil {
			t.Fatalf("unmarshal get epic: %v", err)
		}
		if gotEpic.ID != epic.ID {
			t.Errorf("expected ID %q, got %q", epic.ID, gotEpic.ID)
		}

		// List epics.
		result, err = p.HandleRequest(ctx, "epics", mustMarshal(t, map[string]any{
			"action":     "list",
			"project_id": proj.ID,
		}))
		if err != nil {
			t.Fatalf("list epics: %v", err)
		}
		var epicList struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(result, &epicList); err != nil {
			t.Fatalf("unmarshal list epics: %v", err)
		}
		if len(epicList.Items) != 1 {
			t.Errorf("expected 1 epic, got %d", len(epicList.Items))
		}

		// Update the epic.
		result, err = p.HandleRequest(ctx, "epics", mustMarshal(t, map[string]any{
			"action": "update",
			"id":     epic.ID,
			"name":   "Updated Epic",
			"status": "completed",
		}))
		if err != nil {
			t.Fatalf("update epic: %v", err)
		}
		var updated struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(result, &updated); err != nil {
			t.Fatalf("unmarshal updated epic: %v", err)
		}
		if updated.Name != "Updated Epic" {
			t.Errorf("expected name %q, got %q", "Updated Epic", updated.Name)
		}
		if updated.Status != "completed" {
			t.Errorf("expected status %q, got %q", "completed", updated.Status)
		}

		// Delete the epic.
		_, err = p.HandleRequest(ctx, "epics", mustMarshal(t, map[string]any{
			"action": "delete",
			"id":     epic.ID,
		}))
		if err != nil {
			t.Fatalf("delete epic: %v", err)
		}

		// Verify deleted.
		_, err = p.HandleRequest(ctx, "epics", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     epic.ID,
		}))
		if err == nil {
			t.Fatal("expected error after delete")
		}
	})

	t.Run("designs_create_get_list_update_delete", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create a project first (tasks require project_id, designs require task_id).
		projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create",
			"name":   "Design Project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		var proj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(projResult, &proj); err != nil {
			t.Fatalf("unmarshal project: %v", err)
		}

		// Create a task.
		taskResult, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action":     "create",
			"project_id": proj.ID,
			"name":       "Design Task",
		}))
		if err != nil {
			t.Fatalf("create task: %v", err)
		}
		var task struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(taskResult, &task); err != nil {
			t.Fatalf("unmarshal task: %v", err)
		}

		designContent := "<problem_analysis>test problem</problem_analysis>" +
			"<proposed_solution>test solution</proposed_solution>" +
			"<implementation_plan>test plan</implementation_plan>" +
			"<technical_decisions>test decisions</technical_decisions>" +
			"<testing_strategy>test strategy</testing_strategy>" +
			"<risk_assessment>test risks</risk_assessment>"

		// Create a design.
		result, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "create", "task_id": task.ID, "agent_id": "tool-dispatch-author"}, designContent)))
		if err != nil {
			t.Fatalf("create design: %v", err)
		}
		var design struct {
			ID      string `json:"id"`
			TaskID  string `json:"task_id"`
			Content string `json:"content"`
			Status  string `json:"status"`
		}
		if err := json.Unmarshal(result, &design); err != nil {
			t.Fatalf("unmarshal design: %v", err)
		}
		if design.ID == "" {
			t.Fatal("expected non-empty design ID")
		}
		if design.TaskID != task.ID {
			t.Errorf("expected task_id %q, got %q", task.ID, design.TaskID)
		}
		if design.Content != testfixture.CanonicalDesign(designContent) {
			t.Errorf("expected content to match, got %q", design.Content)
		}

		// Get the design by ID.
		result, err = p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     design.ID,
		}))
		if err != nil {
			t.Fatalf("get design: %v", err)
		}
		var gotDesign struct {
			ID     string `json:"id"`
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(result, &gotDesign); err != nil {
			t.Fatalf("unmarshal get design: %v", err)
		}
		if gotDesign.ID != design.ID {
			t.Errorf("expected ID %q, got %q", design.ID, gotDesign.ID)
		}

		// Get the design by task_id.
		result, err = p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
			"action":  "get_by_task",
			"task_id": task.ID,
		}))
		if err != nil {
			t.Fatalf("get_by_task design: %v", err)
		}
		var gotByTask struct {
			ID     string `json:"id"`
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(result, &gotByTask); err != nil {
			t.Fatalf("unmarshal get_by_task design: %v", err)
		}
		if gotByTask.ID != design.ID {
			t.Errorf("expected ID %q, got %q", design.ID, gotByTask.ID)
		}
		if gotByTask.TaskID != task.ID {
			t.Errorf("expected task_id %q, got %q", task.ID, gotByTask.TaskID)
		}

		// List designs.
		result, err = p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
			"project_id": proj.ID,
			"action":     "list",
			"task_id":    task.ID,
		}))
		if err != nil {
			t.Fatalf("list designs: %v", err)
		}
		var designList struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(result, &designList); err != nil {
			t.Fatalf("unmarshal list designs: %v", err)
		}
		if len(designList.Items) != 1 {
			t.Errorf("expected 1 design, got %d", len(designList.Items))
		}

		// Update the design.
		updatedContent := "<problem_analysis>updated problem</problem_analysis>" +
			"<proposed_solution>updated solution</proposed_solution>" +
			"<implementation_plan>updated plan</implementation_plan>" +
			"<technical_decisions>updated decisions</technical_decisions>" +
			"<testing_strategy>updated strategy</testing_strategy>" +
			"<risk_assessment>updated risks</risk_assessment>"

		result, err = p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "update", "id": design.ID}, updatedContent)))
		if err != nil {
			t.Fatalf("update design: %v", err)
		}
		var updatedDesign struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(result, &updatedDesign); err != nil {
			t.Fatalf("unmarshal updated design: %v", err)
		}
		if updatedDesign.Content != testfixture.CanonicalDesign(updatedContent) {
			t.Errorf("expected updated content, got %q", updatedDesign.Content)
		}

		// Delete the design.
		_, err = p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
			"action": "delete",
			"id":     design.ID,
		}))
		if err != nil {
			t.Fatalf("delete design: %v", err)
		}

		// Verify deleted.
		_, err = p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     design.ID,
		}))
		if err == nil {
			t.Fatal("expected error after delete")
		}
	})

	t.Run("decisions_create_get_list_search", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create a project first (decisions require project_id).
		projResult, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create",
			"name":   "Decision Project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		var proj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(projResult, &proj); err != nil {
			t.Fatalf("unmarshal project: %v", err)
		}

		// Create a decision.
		result, err := p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
			"action":     "create",
			"project_id": proj.ID,
			"title":      "Use PostgreSQL for persistence",
			"rationale":  "Better scaling characteristics than SQLite",
			"decided_by": "human",
		}))
		if err != nil {
			t.Fatalf("create decision: %v", err)
		}
		var decision struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			Rationale    string `json:"rationale"`
			DecisionType string `json:"decision_type"`
			Status       string `json:"status"`
			DecidedBy    string `json:"decided_by"`
		}
		if err := json.Unmarshal(result, &decision); err != nil {
			t.Fatalf("unmarshal decision: %v", err)
		}
		if decision.Title != "Use PostgreSQL for persistence" {
			t.Errorf("expected title %q, got %q", "Use PostgreSQL for persistence", decision.Title)
		}
		if decision.Rationale != "Better scaling characteristics than SQLite" {
			t.Errorf("expected rationale %q, got %q", "Better scaling characteristics than SQLite", decision.Rationale)
		}
		if decision.DecisionType != "technical" {
			t.Errorf("expected decision_type %q, got %q", "technical", decision.DecisionType)
		}
		if decision.Status != "proposed" {
			t.Errorf("expected status %q, got %q", "proposed", decision.Status)
		}
		if decision.DecidedBy != "human" {
			t.Errorf("expected decided_by %q, got %q", "human", decision.DecidedBy)
		}
		if decision.ID == "" {
			t.Fatal("expected non-empty decision ID")
		}

		// Get the decision by ID.
		result, err = p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     decision.ID,
		}))
		if err != nil {
			t.Fatalf("get decision: %v", err)
		}
		var got struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(result, &got); err != nil {
			t.Fatalf("unmarshal get decision: %v", err)
		}
		if got.ID != decision.ID {
			t.Errorf("expected ID %q, got %q", decision.ID, got.ID)
		}

		// List decisions by project_id.
		result, err = p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
			"action":     "list",
			"project_id": proj.ID,
		}))
		if err != nil {
			t.Fatalf("list decisions: %v", err)
		}
		var listResult struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(result, &listResult); err != nil {
			t.Fatalf("unmarshal list decisions: %v", err)
		}
		if len(listResult.Items) != 1 {
			t.Errorf("expected 1 decision, got %d", len(listResult.Items))
		}

		// Search decisions by keyword in title.
		result, err = p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
			"project_id": proj.ID,
			"action":     "search",
			"query":      "PostgreSQL",
		}))
		if err != nil {
			t.Fatalf("search decisions: %v", err)
		}
		var searchResult struct {
			Items []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"items"`
			Pagination struct {
				HasMore bool `json:"has_more"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(result, &searchResult); err != nil {
			t.Fatalf("unmarshal search decisions: %v", err)
		}
		if len(searchResult.Items) != 1 {
			t.Errorf("expected 1 search result, got %d", len(searchResult.Items))
		}
		if len(searchResult.Items) > 0 && searchResult.Items[0].ID != decision.ID {
			t.Errorf("expected search result ID %q, got %q", decision.ID, searchResult.Items[0].ID)
		}
		if searchResult.Pagination.HasMore {
			t.Errorf("expected the complete search page to report has_more=false")
		}
	})

	t.Run("journeys_create_get_list_update_delete", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create a journey (no project_id required, epic_id is optional).
		result, err := p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
			"action":      "create",
			"name":        "User Onboarding",
			"description": "New user onboarding flow",
			"priority":    3,
		}))
		if err != nil {
			t.Fatalf("create journey: %v", err)
		}
		var journey struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Priority    int    `json:"priority"`
			Status      string `json:"status"`
		}
		if err := json.Unmarshal(result, &journey); err != nil {
			t.Fatalf("unmarshal journey: %v", err)
		}
		if journey.Name != "User Onboarding" {
			t.Errorf("expected name %q, got %q", "User Onboarding", journey.Name)
		}
		if journey.Priority != 3 {
			t.Errorf("expected priority 3, got %d", journey.Priority)
		}
		if journey.ID == "" {
			t.Fatal("expected non-empty journey ID")
		}
		if journey.Status != "active" {
			t.Errorf("expected status %q, got %q", "active", journey.Status)
		}

		// Get the journey.
		result, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     journey.ID,
		}))
		if err != nil {
			t.Fatalf("get journey: %v", err)
		}
		var gotJourney struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(result, &gotJourney); err != nil {
			t.Fatalf("unmarshal get journey: %v", err)
		}
		if gotJourney.ID != journey.ID {
			t.Errorf("expected ID %q, got %q", journey.ID, gotJourney.ID)
		}

		// List journeys.
		result, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
			"all_projects": true,
			"action":       "list",
		}))
		if err != nil {
			t.Fatalf("list journeys: %v", err)
		}
		var journeyList struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(result, &journeyList); err != nil {
			t.Fatalf("unmarshal list journeys: %v", err)
		}
		if len(journeyList.Items) != 1 {
			t.Errorf("expected 1 journey, got %d", len(journeyList.Items))
		}

		// Update the journey.
		result, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
			"action": "update",
			"id":     journey.ID,
			"name":   "Updated Onboarding",
			"status": "completed",
		}))
		if err != nil {
			t.Fatalf("update journey: %v", err)
		}
		var updated struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(result, &updated); err != nil {
			t.Fatalf("unmarshal updated journey: %v", err)
		}
		if updated.Name != "Updated Onboarding" {
			t.Errorf("expected name %q, got %q", "Updated Onboarding", updated.Name)
		}
		if updated.Status != "completed" {
			t.Errorf("expected status %q, got %q", "completed", updated.Status)
		}

		// Delete the journey.
		_, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
			"action": "delete",
			"id":     journey.ID,
		}))
		if err != nil {
			t.Fatalf("delete journey: %v", err)
		}

		// Verify deleted.
		_, err = p.HandleRequest(ctx, "journeys", mustMarshal(t, map[string]any{
			"action": "get",
			"id":     journey.ID,
		}))
		if err == nil {
			t.Fatal("expected error after delete")
		}
	})

	t.Run("knowledge_ops", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Test decide with missing required fields — should fail validation.
		_, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"action": "decide",
		}))
		if err == nil {
			t.Fatal("expected error for knowledge/decide with missing fields")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "INVALID_PARAMS" {
			t.Errorf("expected code INVALID_PARAMS for decide missing fields, got %q", pe.Code)
		}

		// Create a project first (decisions require a real project_id FK).
		projRaw, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create",
			"name":   "Knowledge Project",
		}))
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		var proj struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(projRaw, &proj); err != nil {
			t.Fatalf("unmarshal project: %v", err)
		}

		// Test decide with required fields — creates a decision in the local
		// decision store (same path as decisions.create).
		decideRaw, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"action":      "decide",
			"project_id":  proj.ID,
			"title":       "Adopt local knowledge",
			"description": "Knowledge persists locally via decide",
			"type":        "architectural",
			"rationale":   "parity with decisions.create",
			"decided_by":  "human",
		}))
		if err != nil {
			t.Fatalf("decide with required fields: %v", err)
		}
		var created struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(decideRaw, &created); err != nil {
			t.Fatalf("unmarshal created decision: %v", err)
		}
		if created.ID == "" {
			t.Error("decide should return a persisted decision with an ID")
		}
		if created.Title != "Adopt local knowledge" {
			t.Errorf("expected title %q, got %q", "Adopt local knowledge", created.Title)
		}

		// The decision persisted: search finds it.
		foundRaw, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"project_id": proj.ID,
			"action":     "search",
			"query":      "Adopt local knowledge",
		}))
		if err != nil {
			t.Fatalf("search after decide: %v", err)
		}
		if !strings.Contains(string(foundRaw), "Adopt local knowledge") {
			t.Errorf("search should find the decision created via decide, got: %s", string(foundRaw))
		}

		// Test search with a query (should return empty results since no decisions exist).
		result, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"project_id": proj.ID,
			"action":     "search",
			"query":      "test query",
		}))
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		var searchResult struct {
			Items      []any  `json:"items"`
			TotalCount int    `json:"total_count"`
			Query      string `json:"query"`
		}
		if err := json.Unmarshal(result, &searchResult); err != nil {
			t.Fatalf("unmarshal search result: %v", err)
		}
		if searchResult.Query != "test query" {
			t.Errorf("expected query %q, got %q", "test query", searchResult.Query)
		}
		if searchResult.TotalCount != 0 {
			t.Errorf("expected 0 results, got %d", searchResult.TotalCount)
		}

		// Test relate — create a relationship between two fake entities.
		result, err = p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"action":        "relate",
			"source_id":     "entity-1",
			"source_type":   "decision",
			"target_id":     "entity-2",
			"target_type":   "decision",
			"relation_type": "related",
			"description":   "test relationship",
		}))
		if err != nil {
			t.Fatalf("relate: %v", err)
		}
		var rel struct {
			ID           string `json:"id"`
			SourceID     string `json:"source_id"`
			TargetID     string `json:"target_id"`
			RelationType string `json:"relation_type"`
			Description  string `json:"description"`
		}
		if err := json.Unmarshal(result, &rel); err != nil {
			t.Fatalf("unmarshal relationship: %v", err)
		}
		if rel.ID == "" {
			t.Fatal("expected non-empty relationship ID")
		}
		if rel.SourceID != "entity-1" {
			t.Errorf("expected source_id %q, got %q", "entity-1", rel.SourceID)
		}
		if rel.RelationType != "related" {
			t.Errorf("expected relation_type %q, got %q", "related", rel.RelationType)
		}

		// Test context — get context for an entity (should include the relationship we just created).
		result, err = p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"action":      "context",
			"entity_id":   "entity-1",
			"entity_type": "decision",
		}))
		if err != nil {
			t.Fatalf("context: %v", err)
		}
		var ctxResult struct {
			Topic         string `json:"topic"`
			Relationships []any  `json:"relationships"`
		}
		if err := json.Unmarshal(result, &ctxResult); err != nil {
			t.Fatalf("unmarshal context result: %v", err)
		}
		if ctxResult.Topic != "entity-1" {
			t.Errorf("expected topic %q, got %q", "entity-1", ctxResult.Topic)
		}
		if len(ctxResult.Relationships) != 1 {
			t.Errorf("expected 1 relationship, got %d", len(ctxResult.Relationships))
		}

		// Test history — get history for a decision (should be empty).
		result, err = p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"action":      "history",
			"decision_id": "some-decision-id",
		}))
		if err != nil {
			t.Fatalf("history: %v", err)
		}
		var historyResult struct {
			Items      []any               `json:"items"`
			Pagination *mcp.PaginationInfo `json:"pagination"`
		}
		if err := json.Unmarshal(result, &historyResult); err != nil {
			t.Fatalf("unmarshal history result: %v", err)
		}
		if historyResult.Items == nil || historyResult.Pagination == nil || len(historyResult.Items) != 0 || historyResult.Pagination.HasMore {
			t.Fatalf("history result = %s, want an empty items/pagination envelope with has_more=false", result)
		}

	})

	t.Run("unknown_tool", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		_, err := p.HandleRequest(ctx, "unknown_tool", mustMarshal(t, map[string]any{
			"action": "list",
		}))
		if err == nil {
			t.Fatal("expected error for unknown tool")
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) {
			t.Fatalf("expected ProtocolError, got %T: %v", err, err)
		}
		if pe.Code != "NOT_FOUND" {
			t.Errorf("expected code NOT_FOUND, got %q", pe.Code)
		}
	})

	t.Run("project_update_delete", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create.
		result, _ := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create", "name": "Update Me",
		}))
		var proj struct {
			ID string `json:"id"`
		}
		json.Unmarshal(result, &proj)

		// Update.
		result, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "update", "id": proj.ID, "name": "Updated Name",
		}))
		if err != nil {
			t.Fatalf("update: %v", err)
		}
		var updated struct {
			Name string `json:"name"`
		}
		json.Unmarshal(result, &updated)
		if updated.Name != "Updated Name" {
			t.Errorf("expected name %q, got %q", "Updated Name", updated.Name)
		}

		// Delete.
		_, err = p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "delete", "id": proj.ID,
		}))
		if err != nil {
			t.Fatalf("delete: %v", err)
		}

		// Verify deleted.
		_, err = p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "get", "id": proj.ID,
		}))
		if err == nil {
			t.Fatal("expected error after delete")
		}
	})

	t.Run("release_archive_unarchive", func(t *testing.T) {
		p := testPlugin(t)
		ctx := context.Background()

		// Create project and release.
		projResult, _ := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
			"action": "create", "name": "Archive Project",
		}))
		var proj struct {
			ID string `json:"id"`
		}
		json.Unmarshal(projResult, &proj)

		relResult, _ := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "create", "project_id": proj.ID, "name": "v2.0.0",
		}))
		var rel struct {
			ID string `json:"id"`
		}
		json.Unmarshal(relResult, &rel)

		// Archive.
		result, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "archive", "id": rel.ID,
		}))
		if err != nil {
			t.Fatalf("archive: %v", err)
		}
		var archived struct {
			Status string `json:"status"`
		}
		json.Unmarshal(result, &archived)
		if archived.Status != "archived" {
			t.Errorf("expected status %q, got %q", "archived", archived.Status)
		}

		// Unarchive.
		result, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "unarchive", "id": rel.ID,
		}))
		if err != nil {
			t.Fatalf("unarchive: %v", err)
		}
		var unarchived struct {
			Status string `json:"status"`
		}
		json.Unmarshal(result, &unarchived)
		if unarchived.Status != "planned" {
			t.Errorf("expected status %q, got %q", "planned", unarchived.Status)
		}
	})
}

func TestWeftLocalDaemonEnqueue(t *testing.T) {
	p := testPlugin(t)
	envelope, req := guardedPluginAdmission(t, p, "claude")
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	result, err := p.HandleComponentRequest(t.Context(), "daemon", "enqueue", raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeGuardedEnqueueResult(result, envelope); err != nil {
		t.Fatal(err)
	}
	dbProvider, ok := p.store.(interface{ DB() *sql.DB })
	if !ok {
		t.Fatal("store does not expose fixture database")
	}
	var status string
	if err = dbProvider.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id=?`, req.TaskID).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("guarded enqueue row: status=%s error=%v", status, err)
	}
}

func TestWeftLocalDaemonEnqueueRejectsUnknownExecutor(t *testing.T) {
	p := testPlugin(t)
	envelope, _ := guardedPluginAdmission(t, p, "gemini")
	envelope.AvailableExecutors = []string{"claude"}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.HandleComponentRequest(t.Context(), "daemon", "enqueue", raw); err == nil {
		t.Fatal("unknown executor accepted under valid lifecycle authority")
	}
}
