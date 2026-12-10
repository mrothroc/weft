//nolint:dupl // Independent entity boundary fixtures intentionally preserve their original assertions.
package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_TaskDeps_AddAndList(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project and two tasks as prerequisites.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Dep Test Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task One")
	taskOneID := e2eutil.ExtractID(t, t1Out)

	t2Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task Two")
	taskTwoID := e2eutil.ExtractID(t, t2Out)

	// Add dependency: Task One depends on Task Two.
	addOut, _, err := e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskOneID, "--depends-on-task-id", taskTwoID)
	if err != nil {
		t.Fatalf("add dep: %v", err)
	}
	// The plugin proxy returns the created dependency as JSON.
	var dep struct {
		ID              string `json:"id"`
		TaskID          string `json:"task_id"`
		DependsOnTaskID string `json:"depends_on_task_id"`
	}
	if err := json.Unmarshal([]byte(addOut), &dep); err != nil {
		t.Fatalf("add output should be JSON, got error %v for %q", err, addOut)
	}
	if dep.ID == "" {
		t.Errorf("add output should contain a non-empty id, got: %q", addOut)
	}
	if dep.TaskID != taskOneID {
		t.Errorf("add output task_id = %q, want %q", dep.TaskID, taskOneID)
	}
	if dep.DependsOnTaskID != taskTwoID {
		t.Errorf("add output depends_on_task_id = %q, want %q", dep.DependsOnTaskID, taskTwoID)
	}

	// List deps for Task One (default direction).
	listOut, _, err := e2eutil.RunCLI(t, db, "tasks", "list_deps", "--task-id", taskOneID)
	if err != nil {
		t.Fatalf("list deps: %v", err)
	}
	if !strings.Contains(listOut, taskTwoID) {
		t.Errorf("list should show depends-on %s, got: %q", taskTwoID, listOut)
	}
}

func TestCLI_TaskDeps_DirectionBlockedBy(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Dir Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task A")
	taskA := e2eutil.ExtractID(t, t1Out)

	t2Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task B")
	taskB := e2eutil.ExtractID(t, t2Out)

	// A depends on B.
	_, _, _ = e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskA, "--depends-on-task-id", taskB)

	// --direction blocked_by from A's perspective should show B.
	listOut, _, err := e2eutil.RunCLI(t, db, "tasks", "list_deps", "--task-id", taskA, "--direction", "blocked_by")
	if err != nil {
		t.Fatalf("list blocked_by: %v", err)
	}
	if !strings.Contains(listOut, taskB) {
		t.Errorf("blocked_by should show %s, got: %q", taskB, listOut)
	}
}

func TestCLI_TaskDeps_DirectionBlocks(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Blocks Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task A")
	taskA := e2eutil.ExtractID(t, t1Out)

	t2Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task B")
	taskB := e2eutil.ExtractID(t, t2Out)

	// A depends on B.
	_, _, _ = e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskA, "--depends-on-task-id", taskB)

	// --direction blocks from B's perspective should show A.
	listOut, _, err := e2eutil.RunCLI(t, db, "tasks", "list_deps", "--task-id", taskB, "--direction", "blocks")
	if err != nil {
		t.Fatalf("list blocks: %v", err)
	}
	if !strings.Contains(listOut, taskA) {
		t.Errorf("blocks should show %s, got: %q", taskA, listOut)
	}
}

func TestCLI_TaskDeps_Remove(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Remove Dep Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task X")
	taskX := e2eutil.ExtractID(t, t1Out)

	t2Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task Y")
	taskY := e2eutil.ExtractID(t, t2Out)

	// Add and capture the dependency ID.
	addOut := e2eutil.MustRunCLI(t, db, "tasks", "add_dep", "--task-id", taskX, "--depends-on-task-id", taskY)
	depID := e2eutil.ExtractID(t, addOut)

	// Remove it by dependency ID.
	removeOut, _, err := e2eutil.RunCLI(t, db, "tasks", "remove_dep", "--dependency-id", depID)
	if err != nil {
		t.Fatalf("remove dep: %v", err)
	}
	if !strings.Contains(removeOut, "\"deleted\":true") {
		t.Errorf("remove output should report deletion, got: %q", removeOut)
	}

	// List should be empty (empty JSON array).
	listOut, _, err := e2eutil.RunCLI(t, db, "tasks", "list_deps", "--task-id", taskX)
	if err != nil {
		t.Fatalf("list deps: %v", err)
	}
	if strings.Contains(listOut, taskY) {
		t.Errorf("list should not contain %s after removal, got: %q", taskY, listOut)
	}
}

func TestCLI_TaskDeps_SelfDependencyError(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Self Dep Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task Self")
	taskSelf := e2eutil.ExtractID(t, t1Out)

	// Self-dependency should fail.
	_, stderr, err := e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskSelf, "--depends-on-task-id", taskSelf)
	if err == nil {
		t.Fatal("self-dependency should fail with non-zero exit")
	}
	if !strings.Contains(stderr, "itself") {
		t.Errorf("error should mention 'itself', got stderr: %q", stderr)
	}
}

func TestCLI_TaskDeps_CycleDetection(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Cycle Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task A")
	taskA := e2eutil.ExtractID(t, t1Out)

	t2Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task B")
	taskB := e2eutil.ExtractID(t, t2Out)

	t3Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task C")
	taskC := e2eutil.ExtractID(t, t3Out)

	// A -> B -> C (A depends on B, B depends on C).
	_, _, err := e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskA, "--depends-on-task-id", taskB)
	if err != nil {
		t.Fatalf("add A->B: %v", err)
	}

	_, _, err = e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskB, "--depends-on-task-id", taskC)
	if err != nil {
		t.Fatalf("add B->C: %v", err)
	}

	// C -> A would create a cycle, should fail.
	_, stderr, err := e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskC, "--depends-on-task-id", taskA)
	if err == nil {
		t.Fatal("cycle-creating dependency should fail with non-zero exit")
	}
	if !strings.Contains(stderr, "cycle") {
		t.Errorf("error should mention 'cycle', got stderr: %q", stderr)
	}
}

func TestCLI_TaskDeps_CascadeDeleteTask(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Cascade Project")
	projectID := e2eutil.ExtractID(t, projOut)

	t1Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task P")
	taskP := e2eutil.ExtractID(t, t1Out)

	t2Out := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "Task Q")
	taskQ := e2eutil.ExtractID(t, t2Out)

	// P depends on Q.
	_, _, _ = e2eutil.RunCLI(t, db, "tasks", "add_dep", "--task-id", taskP, "--depends-on-task-id", taskQ)

	// Delete Q; cascade should remove the dependency.
	_, _, err := e2eutil.RunCLI(t, db, "tasks", "delete", taskQ)
	if err != nil {
		t.Fatalf("delete task: %v", err)
	}

	// List deps for P should be an empty JSON array now.
	listOut, _, err := e2eutil.RunCLI(t, db, "tasks", "list_deps", "--task-id", taskP)
	if err != nil {
		t.Fatalf("list deps: %v", err)
	}
	var deps []map[string]any
	if err := json.Unmarshal([]byte(listOut), &deps); err != nil {
		t.Fatalf("list output should be a JSON array, got error %v for %q", err, listOut)
	}
	if len(deps) != 0 {
		t.Errorf("expected 0 deps after cascade delete, got %d: %q", len(deps), listOut)
	}
}
