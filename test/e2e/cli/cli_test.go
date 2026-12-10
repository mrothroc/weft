package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_Version(t *testing.T) {
	stdout, _, err := e2eutil.RunCLI(t, e2eutil.TestDB(t), "version")
	if err != nil {
		t.Fatalf("version command failed: %v", err)
	}
	if !strings.Contains(stdout, "weft") {
		t.Errorf("version output should contain 'weft', got: %q", stdout)
	}
}

func TestCLI_CreateProject(t *testing.T) {
	db := e2eutil.TestDB(t)
	stdout, stderr, err := e2eutil.RunCLI(t, db, "projects", "create", "--name", "My Project")
	if err != nil {
		t.Fatalf("create failed: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "My Project") {
		t.Errorf("create output should contain project name, got: %q", stdout)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &created); err != nil {
		t.Fatalf("create output should be JSON, got error %v for %q", err, stdout)
	}
	if created.ID == "" {
		t.Errorf("create JSON output should contain id, got: %q", stdout)
	}
}

func TestCLI_ListProjects(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project first.
	_, _, err := e2eutil.RunCLI(t, db, "projects", "create", "--name", "Listed Project")
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}

	// List should show it.
	stdout, _, err := e2eutil.RunCLI(t, db, "projects", "list")
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(stdout, "Listed Project") {
		t.Errorf("list output should contain project name, got: %q", stdout)
	}
}

func TestCLI_GetProject(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project.
	createOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Get Me", "--description", "A project to get")
	id := e2eutil.ExtractID(t, createOut)

	// Get it.
	stdout, _, err := e2eutil.RunCLI(t, db, "projects", "get", id)
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if !strings.Contains(stdout, "Get Me") {
		t.Errorf("get output should contain project name, got: %q", stdout)
	}
	if !strings.Contains(stdout, "A project to get") {
		t.Errorf("get output should contain description, got: %q", stdout)
	}
}

func TestCLI_UpdateStatus(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project.
	createOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Status Test")
	id := e2eutil.ExtractID(t, createOut)

	// Update status to archived.
	stdout, _, err := e2eutil.RunCLI(t, db, "projects", "update", id, "--status", "archived")
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if !strings.Contains(stdout, "archived") {
		t.Errorf("update output should show archived status, got: %q", stdout)
	}
}

func TestCLI_ListWithStatusFilter(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create two projects.
	createOut1 := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Active Project")
	id1 := e2eutil.ExtractID(t, createOut1)
	_, _, _ = e2eutil.RunCLI(t, db, "projects", "create", "--name", "Another Active")

	// Archive one.
	_, _, err := e2eutil.RunCLI(t, db, "projects", "update", id1, "--status", "archived")
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}

	// List with --status active should not show archived project.
	stdout, _, err := e2eutil.RunCLI(t, db, "projects", "list", "--status", "active")
	if err != nil {
		t.Fatalf("list with status filter failed: %v", err)
	}
	if strings.Contains(stdout, "Active Project") {
		t.Errorf("filtered list should not contain archived project, got: %q", stdout)
	}
	if !strings.Contains(stdout, "Another Active") {
		t.Errorf("filtered list should contain active project, got: %q", stdout)
	}
}

func TestCLI_DeleteProject(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project.
	createOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Delete Me")
	id := e2eutil.ExtractID(t, createOut)

	// Delete it.
	stdout, _, err := e2eutil.RunCLI(t, db, "projects", "delete", id)
	if err != nil {
		t.Fatalf("delete failed: %v", err)
	}
	if !strings.Contains(stdout, "deleted") {
		t.Errorf("delete output should confirm deletion, got: %q", stdout)
	}
}

func TestCLI_GetDeletedProject(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create and delete a project.
	createOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Ghost")
	id := e2eutil.ExtractID(t, createOut)
	_, _, _ = e2eutil.RunCLI(t, db, "projects", "delete", id)

	// Get should fail with non-zero exit.
	_, stderr, err := e2eutil.RunCLI(t, db, "projects", "get", id)
	if err == nil {
		t.Fatal("get of deleted project should fail with non-zero exit")
	}
	if !strings.Contains(stderr, "not found") {
		t.Errorf("stderr should mention 'not found', got: %q", stderr)
	}
}

func TestCLI_CreateWithoutName(t *testing.T) {
	db := e2eutil.TestDB(t)

	_, stderr, err := e2eutil.RunCLI(t, db, "projects", "create")
	if err == nil {
		t.Fatal("create without --name should fail with non-zero exit")
	}
	// Cobra's required flag error or our validation error.
	combined := stderr + " "
	if !strings.Contains(strings.ToLower(combined), "required") &&
		!strings.Contains(strings.ToLower(combined), "invalid") {
		t.Errorf("error output should mention 'required' or 'invalid', got stderr: %q", stderr)
	}
}

func TestCLI_UpdatePreservesFields(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project with name and description.
	createOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Original", "--description", "Keep this")
	id := e2eutil.ExtractID(t, createOut)

	// Update only the name.
	stdout, _, err := e2eutil.RunCLI(t, db, "projects", "update", id, "--name", "Renamed")
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if !strings.Contains(stdout, "Renamed") {
		t.Errorf("update output should show new name, got: %q", stdout)
	}
	if !strings.Contains(stdout, "Keep this") {
		t.Errorf("update should preserve description, got: %q", stdout)
	}
}
