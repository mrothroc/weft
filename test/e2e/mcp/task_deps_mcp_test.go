//nolint:dupl // Independent entity boundary fixtures intentionally preserve their original assertions.
package mcp

import (
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_TaskDeps_AddAndList(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create project + 2 tasks.
	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Dep MCP Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	t1Raw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "MCP Task 1"})
	t1 := e2eutil.ToolObject(t, t1Raw)
	task1ID := e2eutil.StringField(t, t1, "id")

	t2Raw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "MCP Task 2"})
	t2 := e2eutil.ToolObject(t, t2Raw)
	task2ID := e2eutil.StringField(t, t2, "id")

	// Add dependency: task1 depends on task2.
	addRaw := s.CallTool("tasks", map[string]any{
		"action":             "add_dep",
		"task_id":            task1ID,
		"depends_on_task_id": task2ID,
	})
	dep := e2eutil.ToolObject(t, addRaw)
	if dep["task_id"] != task1ID {
		t.Errorf("dep task_id = %v, want %v", dep["task_id"], task1ID)
	}
	if dep["depends_on_task_id"] != task2ID {
		t.Errorf("dep depends_on_task_id = %v, want %v", dep["depends_on_task_id"], task2ID)
	}
	if dep["id"] == nil || dep["id"] == "" {
		t.Error("dep should have a non-empty ID")
	}

	// List deps for task1.
	listRaw := s.CallTool("tasks", map[string]any{
		"action":  "list_deps",
		"task_id": task1ID,
	})
	deps := e2eutil.ToolArray(t, listRaw)
	if len(deps) != 1 {
		t.Fatalf("expected 1 dep, got %d", len(deps))
	}
	if deps[0]["depends_on_task_id"] != task2ID {
		t.Errorf("listed dep depends_on_task_id = %v, want %v", deps[0]["depends_on_task_id"], task2ID)
	}
}

func TestMCP_TaskDeps_DirectionBlockedBy(t *testing.T) {
	assertMCPDependencyDirection(t, "tasks", "name", "task_id", "depends_on_task_id", "blocked_by")
}

func TestMCP_TaskDeps_DirectionBlocks(t *testing.T) {
	assertMCPDependencyDirection(t, "tasks", "name", "task_id", "depends_on_task_id", "blocks")
}

func TestMCP_TaskDeps_RemoveDep(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Rm Dep Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	t1Raw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "T1"})
	t1 := e2eutil.ToolObject(t, t1Raw)
	task1 := e2eutil.StringField(t, t1, "id")

	t2Raw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "T2"})
	t2 := e2eutil.ToolObject(t, t2Raw)
	task2 := e2eutil.StringField(t, t2, "id")

	// Add dependency.
	addRaw := s.CallTool("tasks", map[string]any{
		"action": "add_dep", "task_id": task1, "depends_on_task_id": task2,
	})
	dep := e2eutil.ToolObject(t, addRaw)
	depID := e2eutil.StringField(t, dep, "id")

	// Remove it.
	removeRaw := s.CallTool("tasks", map[string]any{
		"action": "remove_dep", "dependency_id": depID,
	})
	removeText := e2eutil.ToolText(t, removeRaw)
	if !strings.Contains(removeText, "deleted") {
		t.Errorf("remove response should contain 'deleted', got: %q", removeText)
	}

	// List should be empty.
	listRaw := s.CallTool("tasks", map[string]any{
		"action": "list_deps", "task_id": task1,
	})
	deps := e2eutil.ToolArray(t, listRaw)
	if len(deps) != 0 {
		t.Errorf("expected 0 deps after removal, got %d", len(deps))
	}
}

func TestMCP_TaskDeps_SelfDependencyError(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Self Dep MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	t1Raw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "Self"})
	t1 := e2eutil.ToolObject(t, t1Raw)
	taskSelf := e2eutil.StringField(t, t1, "id")

	raw := s.CallTool("tasks", map[string]any{
		"action": "add_dep", "task_id": taskSelf, "depends_on_task_id": taskSelf,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("self-dependency should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "itself") {
		t.Errorf("error should mention 'itself', got: %+v", result.Content)
	}
}

func TestMCP_TaskDeps_CycleDetection(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Cycle MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	// Create A, B, C.
	aRaw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "A"})
	a := e2eutil.ToolObject(t, aRaw)
	taskA := e2eutil.StringField(t, a, "id")

	bRaw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "B"})
	b := e2eutil.ToolObject(t, bRaw)
	taskB := e2eutil.StringField(t, b, "id")

	cRaw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "C"})
	c := e2eutil.ToolObject(t, cRaw)
	taskC := e2eutil.StringField(t, c, "id")

	// A -> B -> C.
	s.CallTool("tasks", map[string]any{"action": "add_dep", "task_id": taskA, "depends_on_task_id": taskB})
	s.CallTool("tasks", map[string]any{"action": "add_dep", "task_id": taskB, "depends_on_task_id": taskC})

	// C -> A would create a cycle.
	raw := s.CallTool("tasks", map[string]any{
		"action": "add_dep", "task_id": taskC, "depends_on_task_id": taskA,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("cycle-creating dependency should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "cycle") {
		t.Errorf("error should mention 'cycle', got: %+v", result.Content)
	}
}

func TestMCP_TaskDeps_CascadeDeleteTask(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Cascade MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	t1Raw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "P"})
	t1 := e2eutil.ToolObject(t, t1Raw)
	taskP := e2eutil.StringField(t, t1, "id")

	t2Raw := s.CallTool("tasks", map[string]any{"action": "create", "project_id": pid, "name": "Q"})
	t2 := e2eutil.ToolObject(t, t2Raw)
	taskQ := e2eutil.StringField(t, t2, "id")

	// P depends on Q.
	s.CallTool("tasks", map[string]any{
		"action": "add_dep", "task_id": taskP, "depends_on_task_id": taskQ,
	})

	// Delete Q.
	s.CallTool("tasks", map[string]any{"action": "delete", "id": taskQ})

	// List deps for P should be empty.
	listRaw := s.CallTool("tasks", map[string]any{"action": "list_deps", "task_id": taskP})
	deps := e2eutil.ToolArray(t, listRaw)
	if len(deps) != 0 {
		t.Errorf("expected 0 deps after cascade delete, got %d", len(deps))
	}
}

func TestCrossMode_TaskDeps_CLICreateMCPVerify(t *testing.T) {
	// Use a single shared database for both CLI and MCP.
	db := filepath.Join(t.TempDir(), "shared-taskdeps.db")

	// Create project + 2 tasks via CLI.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Cross Mode Dep Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Cross A")
	taskA := e2eutil.ExtractID(t, t1Out)

	t2Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Cross B")
	taskB := e2eutil.ExtractID(t, t2Out)

	// Add dep via CLI: A depends on B.
	_, _, err := e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskA, "--depends-on-task-id", taskB)
	if err != nil {
		t.Fatalf("CLI add dep: %v", err)
	}

	// Start MCP and verify.
	s := e2eutil.StartMCP(t, db)
	listRaw := s.CallTool("tasks", map[string]any{
		"action": "list_deps", "task_id": taskA,
	})
	deps := e2eutil.ToolArray(t, listRaw)

	if len(deps) != 1 {
		t.Fatalf("MCP should see 1 dep from CLI, got %d", len(deps))
	}
	if deps[0]["depends_on_task_id"] != taskB {
		t.Errorf("MCP dep depends_on_task_id = %v, want %v", deps[0]["depends_on_task_id"], taskB)
	}
}
