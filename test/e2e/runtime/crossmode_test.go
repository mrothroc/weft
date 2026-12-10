package runtime

import (
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCrossMode_CLIAndMCPShareDatabase(t *testing.T) {
	// Use a single shared database for both CLI and MCP.
	db := filepath.Join(t.TempDir(), "shared.db")

	// Step 1: Create a project via CLI.
	createOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "CLI Project", "--description", "Created by CLI")
	cliProjectID := e2eutil.ExtractID(t, createOut)

	// Step 2: Start MCP mode with the same database.
	s := e2eutil.StartMCP(t, db)

	// Step 3: List via MCP -- should contain the CLI-created project.
	listRaw := s.CallTool("projects", map[string]any{"action": "list"})
	listText := e2eutil.ToolText(t, listRaw)

	projects := e2eutil.ExtractItems(t, listText)

	if len(projects) != 1 {
		t.Fatalf("MCP list should show 1 project (CLI-created), got %d", len(projects))
	}
	if projects[0]["id"] != cliProjectID {
		t.Errorf("MCP list project ID = %v, want %v", projects[0]["id"], cliProjectID)
	}
	if projects[0]["name"] != "CLI Project" {
		t.Errorf("MCP list project Name = %v, want %q", projects[0]["name"], "CLI Project")
	}

	// Step 4: Create a second project via MCP.
	createMCPRaw := s.CallTool("projects", map[string]any{
		"action":      "create",
		"name":        "MCP Project",
		"description": "Created by MCP",
	})
	mcpProject := e2eutil.ToolObject(t, createMCPRaw)
	mcpProjectID := e2eutil.StringField(t, mcpProject, "id")

	// Verify distinct IDs.
	if cliProjectID == mcpProjectID {
		t.Errorf("CLI and MCP project IDs should be distinct: both are %q", cliProjectID)
	}

	// Step 5: List via CLI -- should show both projects.
	listOut, _, err := e2eutil.RunCLI(t, db, "projects", "list")
	if err != nil {
		t.Fatalf("CLI list failed: %v", err)
	}
	if !strings.Contains(listOut, "CLI Project") {
		t.Errorf("CLI list should contain 'CLI Project', got: %q", listOut)
	}
	if !strings.Contains(listOut, "MCP Project") {
		t.Errorf("CLI list should contain 'MCP Project', got: %q", listOut)
	}
}

func TestCrossMode_EpicsCLIAndMCP(t *testing.T) {
	// Use a single shared database for both CLI and MCP.
	db := filepath.Join(t.TempDir(), "shared-epics.db")

	// Step 1: Create a project via CLI (required for epics).
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Cross Epic Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Step 2: Create an epic via CLI.
	epicOut := e2eutil.MustRunCLI(t, db, "epics", "create", "--project-id", projectID, "--name", "CLI Epic", "--description", "Created by CLI")
	cliEpicID := e2eutil.ExtractID(t, epicOut)

	// Step 3: Start MCP mode with the same database.
	s := e2eutil.StartMCP(t, db)

	// Step 4: Get the CLI-created epic via MCP.
	getRaw := s.CallTool("epics", map[string]any{"action": "get", "id": cliEpicID})
	fetched := e2eutil.ToolObject(t, getRaw)

	if fetched["id"] != cliEpicID {
		t.Errorf("MCP get epic ID = %v, want %v", fetched["id"], cliEpicID)
	}
	if fetched["name"] != "CLI Epic" {
		t.Errorf("MCP get epic Name = %v, want %q", fetched["name"], "CLI Epic")
	}
	if fetched["description"] != "Created by CLI" {
		t.Errorf("MCP get epic Description = %v, want %q", fetched["description"], "Created by CLI")
	}

	// Step 5: List epics via MCP — should contain the CLI-created epic.
	listRaw := s.CallTool("epics", map[string]any{"action": "list", "project_id": projectID})
	listText := e2eutil.ToolText(t, listRaw)
	epics := e2eutil.ExtractItems(t, listText)
	if len(epics) != 1 {
		t.Fatalf("MCP list should show 1 epic (CLI-created), got %d", len(epics))
	}

	// Step 6: Create a second epic via MCP.
	createMCPRaw := s.CallTool("epics", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "MCP Epic",
	})
	mcpEpic := e2eutil.ToolObject(t, createMCPRaw)
	mcpEpicID := e2eutil.StringField(t, mcpEpic, "id")

	if cliEpicID == mcpEpicID {
		t.Errorf("CLI and MCP epic IDs should be distinct: both are %q", cliEpicID)
	}

	// Step 7: List via CLI — should show both epics.
	listOut, _, err := e2eutil.RunCLI(t, db, "epics", "list", "--project-id", projectID)
	if err != nil {
		t.Fatalf("CLI list failed: %v", err)
	}
	if !strings.Contains(listOut, "CLI Epic") {
		t.Errorf("CLI list should contain 'CLI Epic', got: %q", listOut)
	}
	if !strings.Contains(listOut, "MCP Epic") {
		t.Errorf("CLI list should contain 'MCP Epic', got: %q", listOut)
	}

}
