package cli

import (
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_JourneyLifecycle(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a journey without an epic (epic_id is optional).
	createOut := e2eutil.MustRunCLI(t, db, "journeys", "create", "--name", "Login Journey", "--description", "User login flow")
	if !strings.Contains(createOut, "Login Journey") {
		t.Errorf("create output should contain journey name, got: %q", createOut)
	}
	journeyID := e2eutil.ExtractID(t, createOut)

	// Verify default status is active.
	if !strings.Contains(createOut, "active") {
		t.Errorf("create should show default status 'active', got: %q", createOut)
	}

	// List journeys.
	listOut, _, err := e2eutil.RunCLI(t, db, "journeys", "list", "--all-projects")
	if err != nil {
		t.Fatalf("list journeys: %v", err)
	}
	if !strings.Contains(listOut, "Login Journey") {
		t.Errorf("list should contain journey name, got: %q", listOut)
	}

	// Get journey.
	getOut, _, err := e2eutil.RunCLI(t, db, "journeys", "get", journeyID)
	if err != nil {
		t.Fatalf("get journey: %v", err)
	}
	if !strings.Contains(getOut, "Login Journey") {
		t.Errorf("get should contain journey name, got: %q", getOut)
	}
	if !strings.Contains(getOut, "User login flow") {
		t.Errorf("get should contain description, got: %q", getOut)
	}

	// Update status.
	updateOut, _, err := e2eutil.RunCLI(t, db, "journeys", "update", journeyID, "--status", "completed")
	if err != nil {
		t.Fatalf("update journey: %v", err)
	}
	if !strings.Contains(updateOut, "completed") {
		t.Errorf("update should show new status, got: %q", updateOut)
	}
	if !strings.Contains(updateOut, "Login Journey") {
		t.Errorf("update should preserve name, got: %q", updateOut)
	}

	// Delete journey.
	deleteOut, _, err := e2eutil.RunCLI(t, db, "journeys", "delete", journeyID)
	if err != nil {
		t.Fatalf("delete journey: %v", err)
	}
	if !strings.Contains(strings.ToLower(deleteOut), "deleted") {
		t.Errorf("delete should confirm deletion, got: %q", deleteOut)
	}

	// Verify gone.
	_, stderr, err := e2eutil.RunCLI(t, db, "journeys", "get", journeyID)
	if err == nil {
		t.Fatal("get deleted journey should fail")
	}
	if !strings.Contains(stderr, "not found") {
		t.Errorf("stderr should mention not found, got: %q", stderr)
	}
}

func TestCLI_JourneyWithEpic(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create project -> epic -> journey with epic.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Journey Epic Project")
	projectID := e2eutil.ExtractID(t, projOut)

	epicOut := e2eutil.MustRunCLI(t, db, "epics", "create", "--project-id", projectID, "--name", "Parent Epic")
	epicID := e2eutil.ExtractID(t, epicOut)

	// Create journey linked to the epic.
	createOut := e2eutil.MustRunCLI(t, db, "journeys", "create", "--name", "Linked Journey", "--epic-id", epicID)
	journeyID := e2eutil.ExtractID(t, createOut)

	// Get journey and verify epic ID shows.
	getOut, _, err := e2eutil.RunCLI(t, db, "journeys", "get", journeyID)
	if err != nil {
		t.Fatalf("get journey: %v", err)
	}
	if !strings.Contains(getOut, epicID) {
		t.Errorf("get should show epic ID %s, got: %q", epicID, getOut)
	}
}

func TestCLI_JourneyCascadeDelete(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create project -> epic -> journey.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Cascade Journey Project")
	projectID := e2eutil.ExtractID(t, projOut)

	epicOut := e2eutil.MustRunCLI(t, db, "epics", "create", "--project-id", projectID, "--name", "Cascade Epic")
	epicID := e2eutil.ExtractID(t, epicOut)

	_, _, err := e2eutil.RunCLI(t, db, "journeys", "create", "--name", "Cascade Journey", "--epic-id", epicID)
	if err != nil {
		t.Fatalf("create journey: %v", err)
	}

	// Delete the epic (should cascade-delete the journey).
	_, _, err = e2eutil.RunCLI(t, db, "epics", "delete", epicID)
	if err != nil {
		t.Fatalf("delete epic: %v", err)
	}

	// List journeys filtered by the deleted epic. Expect empty output.
	listOut, _, err := e2eutil.RunCLI(t, db, "journeys", "list", "--project-id", projectID, "--epic-id", epicID)
	if err != nil {
		t.Fatalf("list journeys after cascade: %v", err)
	}
	if strings.Contains(listOut, "Cascade Journey") {
		t.Errorf("journeys should be empty after epic cascade delete, got: %q", listOut)
	}
}
