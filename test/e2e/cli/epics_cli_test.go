package cli

import (
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_EpicLifecycle(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project first (epics require a project).
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Epic Lifecycle Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Create an epic.
	createOut := e2eutil.MustRunCLI(t, db, "epics", "create", "--project-id", projectID, "--name", "Auth Epic", "--description", "Authentication feature")
	if !strings.Contains(createOut, "Auth Epic") {
		t.Errorf("create output should contain epic name, got: %q", createOut)
	}
	epicID := e2eutil.ExtractID(t, createOut)

	// List epics.
	listOut, _, err := e2eutil.RunCLI(t, db, "epics", "list", "--project-id", projectID)
	if err != nil {
		t.Fatalf("list epics: %v", err)
	}
	if !strings.Contains(listOut, "Auth Epic") {
		t.Errorf("list should contain epic name, got: %q", listOut)
	}

	// Get epic.
	getOut, _, err := e2eutil.RunCLI(t, db, "epics", "get", epicID)
	if err != nil {
		t.Fatalf("get epic: %v", err)
	}
	if !strings.Contains(getOut, "Auth Epic") {
		t.Errorf("get should contain epic name, got: %q", getOut)
	}
	if !strings.Contains(getOut, "Authentication feature") {
		t.Errorf("get should contain description, got: %q", getOut)
	}
	if !strings.Contains(getOut, "planned") {
		t.Errorf("get should show default status 'planned', got: %q", getOut)
	}

	// Update status.
	updateOut, _, err := e2eutil.RunCLI(t, db, "epics", "update", epicID, "--status", "active")
	if err != nil {
		t.Fatalf("update epic: %v", err)
	}
	if !strings.Contains(updateOut, "active") {
		t.Errorf("update should show new status, got: %q", updateOut)
	}
	// Verify name preserved.
	if !strings.Contains(updateOut, "Auth Epic") {
		t.Errorf("update should preserve name, got: %q", updateOut)
	}

	// Delete epic.
	deleteOut, _, err := e2eutil.RunCLI(t, db, "epics", "delete", epicID)
	if err != nil {
		t.Fatalf("delete epic: %v", err)
	}
	if !strings.Contains(strings.ToLower(deleteOut), "deleted") {
		t.Errorf("delete should confirm deletion, got: %q", deleteOut)
	}

	// Verify gone.
	_, stderr, err := e2eutil.RunCLI(t, db, "epics", "get", epicID)
	if err == nil {
		t.Fatal("get deleted epic should fail")
	}
	if !strings.Contains(stderr, "not found") {
		t.Errorf("stderr should mention not found, got: %q", stderr)
	}
}

func TestCLI_EpicRequiresProjectID(t *testing.T) {
	db := e2eutil.TestDB(t)

	_, stderr, err := e2eutil.RunCLI(t, db, "epics", "create", "--name", "No Project Epic")
	if err == nil {
		t.Fatal("create epic without --project-id should fail")
	}
	combined := strings.ToLower(stderr)
	if !strings.Contains(combined, "required") && !strings.Contains(combined, "project") {
		t.Errorf("error should mention required flag, got stderr: %q", stderr)
	}
}

func TestCLI_EpicPriority(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Priority Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Create with explicit priority.
	createOut := e2eutil.MustRunCLI(t, db, "epics", "create", "--project-id", projectID, "--name", "High Priority Epic", "--priority", "8")
	epicID := e2eutil.ExtractID(t, createOut)

	// Get and verify priority persists.
	getOut, _, err := e2eutil.RunCLI(t, db, "epics", "get", epicID)
	if err != nil {
		t.Fatalf("get epic: %v", err)
	}
	if !strings.Contains(getOut, "8") {
		t.Errorf("get should show priority 8, got: %q", getOut)
	}
}

func TestCLI_EpicCascadeDelete(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create project.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Cascade Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Create epic under the project.
	_, _, err := e2eutil.RunCLI(t, db, "epics", "create", "--project-id", projectID, "--name", "Cascade Epic")
	if err != nil {
		t.Fatalf("create epic: %v", err)
	}

	// Delete the project (should cascade-delete the epic).
	_, _, err = e2eutil.RunCLI(t, db, "projects", "delete", projectID)
	if err != nil {
		t.Fatalf("delete project: %v", err)
	}

	// List epics for the now-deleted project. Expect empty output (no epics).
	listOut, _, err := e2eutil.RunCLI(t, db, "epics", "list", "--project-id", projectID)
	if err != nil {
		t.Fatalf("list epics after cascade: %v", err)
	}
	if strings.Contains(listOut, "Cascade Epic") {
		t.Errorf("epics should be empty after project cascade delete, got: %q", listOut)
	}
}
