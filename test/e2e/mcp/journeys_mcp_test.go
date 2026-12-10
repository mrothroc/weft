package mcp

import (
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_CreateJourney(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create a journey without epic_id (it's optional).
	raw := s.CallTool("journeys", map[string]any{
		"action":      "create",
		"name":        "Standalone Journey",
		"description": "No epic needed",
	})
	journey := e2eutil.ToolObject(t, raw)
	if journey["name"] != "Standalone Journey" {
		t.Errorf("name = %v, want Standalone Journey", journey["name"])
	}
	if journey["status"] != "active" {
		t.Errorf("status = %v, want active", journey["status"])
	}
	if journey["description"] != "No epic needed" {
		t.Errorf("description = %v, want No epic needed", journey["description"])
	}
	if journey["id"] == nil || journey["id"] == "" {
		t.Error("journey should have a non-empty ID")
	}
}

func TestMCP_JourneyWithEpic(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create project -> epic -> journey with epic_id.
	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Journey Epic Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	epicRaw := s.CallTool("epics", map[string]any{"action": "create", "project_id": pid, "name": "Parent Epic"})
	epic := e2eutil.ToolObject(t, epicRaw)
	epicID := e2eutil.StringField(t, epic, "id")

	raw := s.CallTool("journeys", map[string]any{
		"action":  "create",
		"name":    "Linked Journey",
		"epic_id": epicID,
	})
	journey := e2eutil.ToolObject(t, raw)
	if journey["epic_id"] != epicID {
		t.Errorf("epic_id = %v, want %v", journey["epic_id"], epicID)
	}
	if journey["name"] != "Linked Journey" {
		t.Errorf("name = %v, want Linked Journey", journey["name"])
	}
}

func TestMCP_ListJourneys(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	s.CallTool("journeys", map[string]any{"action": "create", "name": "Journey A"})
	s.CallTool("journeys", map[string]any{"action": "create", "name": "Journey B"})

	raw := s.CallTool("journeys", map[string]any{"action": "list", "all_projects": true})
	text := e2eutil.ToolText(t, raw)
	journeys := e2eutil.ExtractItems(t, text)
	if len(journeys) != 2 {
		t.Errorf("expected 2 journeys, got %d", len(journeys))
	}
}

func TestMCP_GetJourney(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	createRaw := s.CallTool("journeys", map[string]any{
		"action": "create", "name": "Get Me Journey", "description": "Detailed journey",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("journeys", map[string]any{"action": "get", "id": id})
	fetched := e2eutil.ToolObject(t, raw)

	if fetched["id"] != id {
		t.Errorf("id = %v, want %v", fetched["id"], id)
	}
	if fetched["description"] != "Detailed journey" {
		t.Errorf("description = %v, want Detailed journey", fetched["description"])
	}
}

func TestMCP_UpdateJourney(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	createRaw := s.CallTool("journeys", map[string]any{
		"action": "create", "name": "Original Journey", "description": "Keep this",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("journeys", map[string]any{
		"action": "update", "id": id, "status": "completed",
	})
	updated := e2eutil.ToolObject(t, raw)

	if updated["status"] != "completed" {
		t.Errorf("status = %v, want completed", updated["status"])
	}
	if updated["name"] != "Original Journey" {
		t.Errorf("name should be preserved, got %v", updated["name"])
	}
	if updated["description"] != "Keep this" {
		t.Errorf("description should be preserved, got %v", updated["description"])
	}
}

func TestMCP_DeleteJourney(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	createRaw := s.CallTool("journeys", map[string]any{
		"action": "create", "name": "Delete Me Journey",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("journeys", map[string]any{"action": "delete", "id": id})
	text := e2eutil.ToolText(t, raw)
	if !strings.Contains(text, "deleted") {
		t.Errorf("delete response should contain 'deleted', got: %q", text)
	}

	// Verify gone.
	getRaw := s.CallTool("journeys", map[string]any{"action": "get", "id": id})
	result := e2eutil.ParseToolResult(t, getRaw)
	if !result.IsError {
		t.Fatal("get deleted journey should have isError=true")
	}
}

func TestMCP_JourneyListFilter(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create project -> epic -> journey linked to epic.
	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Filter Journey Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	epicRaw := s.CallTool("epics", map[string]any{"action": "create", "project_id": pid, "name": "Filter Epic"})
	epic := e2eutil.ToolObject(t, epicRaw)
	epicID := e2eutil.StringField(t, epic, "id")

	// Create one journey with the epic, one without.
	s.CallTool("journeys", map[string]any{"action": "create", "name": "With Epic", "epic_id": epicID})
	s.CallTool("journeys", map[string]any{"action": "create", "name": "Without Epic"})

	// Filter by epic_id should return only one.
	raw := s.CallTool("journeys", map[string]any{"action": "list", "project_id": pid, "epic_id": epicID})
	text := e2eutil.ToolText(t, raw)
	journeys := e2eutil.ExtractItems(t, text)
	if len(journeys) != 1 {
		t.Errorf("expected 1 journey with epic, got %d", len(journeys))
	}
	if len(journeys) > 0 && journeys[0]["name"] != "With Epic" {
		t.Errorf("filtered journey should be 'With Epic', got %v", journeys[0]["name"])
	}
}

func TestMCP_JourneyOptionalEpic(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create journey without epic_id.
	raw := s.CallTool("journeys", map[string]any{
		"action": "create",
		"name":   "No Epic Journey",
	})
	journey := e2eutil.ToolObject(t, raw)
	// epic_id should be empty string (not nil) in the response.
	epicID, _ := journey["epic_id"].(string)
	if epicID != "" {
		t.Errorf("epic_id should be empty, got %q", epicID)
	}
	if journey["name"] != "No Epic Journey" {
		t.Errorf("name = %v, want No Epic Journey", journey["name"])
	}
}
