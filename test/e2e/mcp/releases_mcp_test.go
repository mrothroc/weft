package mcp

import (
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_CreateRelease(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create a project first.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Release Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	// Create a release.
	raw := s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v1.0.0",
	})
	release := e2eutil.ToolObject(t, raw)
	if release["name"] != "v1.0.0" {
		t.Errorf("name = %v, want v1.0.0", release["name"])
	}
	if release["project_id"] != projectID {
		t.Errorf("project_id = %v, want %v", release["project_id"], projectID)
	}
	if release["status"] != "planned" {
		t.Errorf("status = %v, want planned", release["status"])
	}
}

func TestMCP_ListReleases(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "List Rel Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v1.0"})
	s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v2.0"})

	raw := s.CallTool("releases", map[string]any{"action": "list", "project_id": pid})
	text := e2eutil.ToolText(t, raw)
	releases := e2eutil.ExtractItems(t, text)
	if len(releases) != 2 {
		t.Errorf("expected 2 releases, got %d", len(releases))
	}
}

//nolint:dupl // Independent entity boundary; preserve the original assertions.
func TestMCP_GetRelease(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Get Rel Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	createRaw := s.CallTool("releases", map[string]any{
		"action": "create", "project_id": pid, "name": "v1.0", "description": "Detailed",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("releases", map[string]any{"action": "get", "id": id})
	fetched := e2eutil.ToolObject(t, raw)

	if fetched["id"] != id {
		t.Errorf("id = %v, want %v", fetched["id"], id)
	}
	if fetched["description"] != "Detailed" {
		t.Errorf("description = %v, want Detailed", fetched["description"])
	}
}

func TestMCP_UpdateRelease(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Update Rel Project"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	createRaw := s.CallTool("releases", map[string]any{
		"action": "create", "project_id": pid, "name": "v1.0", "description": "Keep this",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          pid,
		"release_id":          id,
		"name":                "Wire release update",
		"description":         "Provide enough plan evidence for plan_review.",
		"acceptance_criteria": "Release status update preserves existing fields.",
	})

	// NOTE: The "deployed" transition is gated by ReleaseShippedGate
	// (see plugins/weft-local/internal/gates) and has its own coverage in
	// storage_handler_release_deploy_gate_test.go. This test asserts field
	// preservation across a plan_review-gated update.
	raw := s.CallTool("releases", map[string]any{
		"action": "update", "id": id, "status": "in_progress",
	})
	updated := e2eutil.ToolObject(t, raw)

	if updated["status"] != "in_progress" {
		t.Errorf("status = %v, want in_progress", updated["status"])
	}
	if updated["name"] != "v1.0" {
		t.Errorf("name should be preserved, got %v", updated["name"])
	}
	if updated["description"] != "Keep this" {
		t.Errorf("description should be preserved, got %v", updated["description"])
	}
}

func TestMCP_DeleteRelease(t *testing.T) {
	assertMCPDeleteRoundTrip(t, "releases", "name", "v1.0")
}
