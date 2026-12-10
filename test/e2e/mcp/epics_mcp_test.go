package mcp

import (
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_CreateEpic(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create a project first.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Epic Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	// Create an epic with all fields.
	raw := s.CallTool("epics", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"name":                "Auth Epic",
		"description":         "Authentication feature",
		"priority":            8,
		"acceptance_criteria": "All auth tests pass",
	})
	epic := e2eutil.ToolObject(t, raw)
	if epic["name"] != "Auth Epic" {
		t.Errorf("name = %v, want Auth Epic", epic["name"])
	}
	if epic["project_id"] != projectID {
		t.Errorf("project_id = %v, want %v", epic["project_id"], projectID)
	}
	if epic["status"] != "planned" {
		t.Errorf("status = %v, want planned", epic["status"])
	}
	if epic["description"] != "Authentication feature" {
		t.Errorf("description = %v, want Authentication feature", epic["description"])
	}
	// JSON numbers are float64.
	if epic["priority"] != float64(8) {
		t.Errorf("priority = %v, want 8", epic["priority"])
	}
	if epic["acceptance_criteria"] != "All auth tests pass" {
		t.Errorf("acceptance_criteria = %v, want All auth tests pass", epic["acceptance_criteria"])
	}
	if epic["id"] == nil || epic["id"] == "" {
		t.Error("epic should have a non-empty ID")
	}
}

func TestMCP_ListEpics(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "List Epics Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	s.CallTool("epics", map[string]any{"action": "create", "project_id": pid, "name": "Epic A"})
	s.CallTool("epics", map[string]any{"action": "create", "project_id": pid, "name": "Epic B"})

	raw := s.CallTool("epics", map[string]any{"action": "list", "project_id": pid})
	text := e2eutil.ToolText(t, raw)
	epics := e2eutil.ExtractItems(t, text)
	if len(epics) != 2 {
		t.Errorf("expected 2 epics, got %d", len(epics))
	}
}

//nolint:dupl // Independent entity boundary; preserve the original assertions.
func TestMCP_GetEpic(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Get Epic Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	createRaw := s.CallTool("epics", map[string]any{
		"action": "create", "project_id": pid, "name": "Get Me Epic", "description": "Detailed epic",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("epics", map[string]any{"action": "get", "id": id})
	fetched := e2eutil.ToolObject(t, raw)

	if fetched["id"] != id {
		t.Errorf("id = %v, want %v", fetched["id"], id)
	}
	if fetched["description"] != "Detailed epic" {
		t.Errorf("description = %v, want Detailed epic", fetched["description"])
	}
}

func TestMCP_UpdateEpic(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Update Epic Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	createRaw := s.CallTool("epics", map[string]any{
		"action": "create", "project_id": pid, "name": "Original Epic", "description": "Keep this",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("epics", map[string]any{
		"action": "update", "id": id, "status": "active",
	})
	updated := e2eutil.ToolObject(t, raw)

	if updated["status"] != "active" {
		t.Errorf("status = %v, want active", updated["status"])
	}
	if updated["name"] != "Original Epic" {
		t.Errorf("name should be preserved, got %v", updated["name"])
	}
	if updated["description"] != "Keep this" {
		t.Errorf("description should be preserved, got %v", updated["description"])
	}
}

func TestMCP_DeleteEpic(t *testing.T) {
	assertMCPDeleteRoundTrip(t, "epics", "name", "Delete Me Epic")
}

func TestMCP_EpicListFilter(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Filter Epics Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	// Create two epics (both default to "planned").
	createRaw := s.CallTool("epics", map[string]any{"action": "create", "project_id": pid, "name": "Epic One"})
	created := e2eutil.ToolObject(t, createRaw)
	epicOneID := e2eutil.StringField(t, created, "id")

	s.CallTool("epics", map[string]any{"action": "create", "project_id": pid, "name": "Epic Two"})

	// Update one to active.
	s.CallTool("epics", map[string]any{"action": "update", "id": epicOneID, "status": "active"})

	// Filter by status=active should return only one epic.
	raw := s.CallTool("epics", map[string]any{"action": "list", "project_id": pid, "status": "active"})
	text := e2eutil.ToolText(t, raw)
	epics := e2eutil.ExtractItems(t, text)
	if len(epics) != 1 {
		t.Errorf("expected 1 active epic, got %d", len(epics))
	}
	if len(epics) > 0 && epics[0]["name"] != "Epic One" {
		t.Errorf("active epic should be 'Epic One', got %v", epics[0]["name"])
	}
}

func TestMCP_EpicInvalidAction(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	raw := s.CallTool("epics", map[string]any{"action": "bogus"})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("bogus action should have isError=true")
	}
}
