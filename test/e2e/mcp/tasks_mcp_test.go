package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_CreateTask(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create a project first.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Task Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	// Create a task.
	raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Build feature X",
	})
	task := e2eutil.ToolObject(t, raw)
	if task["title"] != "Build feature X" {
		t.Errorf("name (title) = %v, want Build feature X", task["title"])
	}
	if task["project_id"] != projectID {
		t.Errorf("project_id = %v, want %v", task["project_id"], projectID)
	}
	if task["status"] != "todo" {
		t.Errorf("status = %v, want todo", task["status"])
	}
	if task["priority"] != "medium" {
		t.Errorf("priority = %v, want medium", task["priority"])
	}
}

func TestMCP_ListTasks(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "List Tasks Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "Task One"})
	s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "Task Two"})

	raw := s.CallTool("tasks", map[string]any{"action": "list", "project_id": pid})
	text := e2eutil.ToolText(t, raw)
	tasks := e2eutil.ExtractItems(t, text)
	if len(tasks) != 2 {
		t.Errorf("expected 2 tasks, got %d", len(tasks))
	}
}

//nolint:dupl // Independent entity boundary; preserve the original assertions.
func TestMCP_GetTask(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Get Task Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	createRaw := s.CallTool("tasks", map[string]any{
		"action": "create", "project_id": pid, "name": "Get Me", "description": "Detailed task",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("tasks", map[string]any{"action": "get", "id": id})
	fetched := e2eutil.ToolObject(t, raw)

	if fetched["id"] != id {
		t.Errorf("id = %v, want %v", fetched["id"], id)
	}
	if fetched["name"] != "Get Me" || fetched["title"] != nil {
		t.Errorf("get name = %v, retired title = %v", fetched["name"], fetched["title"])
	}
	if fetched["description"] != "Detailed task" {
		t.Errorf("description = %v, want Detailed task", fetched["description"])
	}
}

func TestMCP_UpdateTask(t *testing.T) {
	t.Run("RejectsIncompleteReleaseWaiver", func(t *testing.T) {
		db := e2eutil.MCPDB(t)
		session := e2eutil.StartMCP(t, db)
		project := e2eutil.ToolObject(t, session.CallTool("projects", map[string]any{"action": "create", "name": "Release waiver"}))
		task := e2eutil.ToolObject(t, session.CallTool("tasks", map[string]any{"action": "create", "project_id": e2eutil.StringField(t, project, "id"), "name": "Task"}))
		for _, action := range []string{"claim", "update"} {
			args := map[string]any{"action": action, "task_id": e2eutil.StringField(t, task, "id"), "claim_waiver_reason": "alone"}
			if action == "claim" {
				args["agent_id"] = "worker"
			} else {
				args["status"] = "in_progress"
			}
			reply := session.CallTool("tasks", args)
			encoded, err := json.Marshal(reply)
			if err != nil || !strings.Contains(string(encoded), "incomplete_claim_waiver") ||
				!strings.Contains(string(encoded), "claim_waiver_approved_by and claim_waiver_reason are both required together for a release claim waiver") {
				t.Fatalf("%s: response=%s err=%v", action, encoded, err)
			}
		}
	})

	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Update Task Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	createRaw := s.CallTool("tasks", map[string]any{
		"action": "create", "project_id": pid, "name": "Update Me", "description": "Keep this",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "operator"}))
	e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "update", "task_id": id, "status": "in_progress"}))
	// Use force to bypass process state machine validation. The test focuses on
	// verifying that update preserves fields and auto-sets completed_at, not on
	// testing the state machine transitions (which are process-dependent and
	// covered by internal/service tests).
	raw := s.CallTool("tasks", map[string]any{
		"action": "update", "id": id, "status": "completed", "force": true,
	})
	updated := e2eutil.ToolObject(t, raw)

	if updated["status"] != "completed" {
		t.Errorf("status = %v, want completed", updated["status"])
	}
	if updated["title"] != "Update Me" {
		t.Errorf("name (title) should be preserved, got %v", updated["title"])
	}
	if updated["description"] != "Keep this" {
		t.Errorf("description should be preserved, got %v", updated["description"])
	}
	// completed_at should be set.
	if updated["completed_at"] == nil || updated["completed_at"] == "" {
		t.Errorf("completed_at should be set when status is completed, got %v", updated["completed_at"])
	}
}

func TestMCP_DeleteTask(t *testing.T) {
	assertMCPDeleteRoundTrip(t, "tasks", "name", "Delete Me")
}

func TestMCP_CreateTaskWithAllFields(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Full Task Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	relRaw := s.CallTool("releases", map[string]any{
		"action": "create", "project_id": pid, "name": "v1.0",
	})
	rel := e2eutil.ToolObject(t, relRaw)
	rid := e2eutil.StringField(t, rel, "id")

	raw := s.CallTool("tasks", map[string]any{
		"action":         "create",
		"project_id":     pid,
		"release_id":     rid,
		"name":           "Full task",
		"description":    "All fields set",
		"priority":       "critical",
		"assigned_agent": "bob",
	})
	task := e2eutil.ToolObject(t, raw)
	if task["title"] != "Full task" {
		t.Errorf("name (title) = %v, want Full task", task["title"])
	}
	if task["release_id"] != rid {
		t.Errorf("release_id = %v, want %v", task["release_id"], rid)
	}
	if task["priority"] != "critical" {
		t.Errorf("priority = %v, want critical", task["priority"])
	}
	id := e2eutil.StringField(t, task, "id")
	readback := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "task_id": id}))
	if readback["assigned_agent"] != "bob" || readback["name"] != "Full task" {
		t.Fatalf("canonical task readback: %+v", readback)
	}
}
