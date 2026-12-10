//nolint:dupl // Independent entity boundary fixtures intentionally preserve their original assertions.
package mcp

import (
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_ReleaseDeps_AddAndList(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create project + 2 releases.
	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Rel Dep MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	r1Raw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v1.0"})
	r1 := e2eutil.ToolObject(t, r1Raw)
	rel1 := e2eutil.StringField(t, r1, "id")

	r2Raw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v2.0"})
	r2 := e2eutil.ToolObject(t, r2Raw)
	rel2 := e2eutil.StringField(t, r2, "id")

	// Add dependency: v2.0 depends on v1.0.
	addRaw := s.CallTool("releases", map[string]any{
		"action":                "add_dep",
		"release_id":            rel2,
		"depends_on_release_id": rel1,
	})
	dep := e2eutil.ToolObject(t, addRaw)
	if dep["release_id"] != rel2 {
		t.Errorf("dep release_id = %v, want %v", dep["release_id"], rel2)
	}
	if dep["depends_on_release_id"] != rel1 {
		t.Errorf("dep depends_on_release_id = %v, want %v", dep["depends_on_release_id"], rel1)
	}
	if dep["id"] == nil || dep["id"] == "" {
		t.Error("dep should have a non-empty ID")
	}

	// List deps for rel2.
	listRaw := s.CallTool("releases", map[string]any{
		"action":     "list_deps",
		"release_id": rel2,
	})
	deps := e2eutil.ToolArray(t, listRaw)
	if len(deps) != 1 {
		t.Fatalf("expected 1 dep, got %d", len(deps))
	}
	if deps[0]["depends_on_release_id"] != rel1 {
		t.Errorf("listed dep depends_on_release_id = %v, want %v", deps[0]["depends_on_release_id"], rel1)
	}
}

func TestMCP_ReleaseDeps_DirectionBlockedBy(t *testing.T) {
	assertMCPDependencyDirection(t, "releases", "name", "release_id", "depends_on_release_id", "blocked_by")
}

func TestMCP_ReleaseDeps_DirectionBlocks(t *testing.T) {
	assertMCPDependencyDirection(t, "releases", "name", "release_id", "depends_on_release_id", "blocks")
}

func TestMCP_ReleaseDeps_RemoveDep(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Rel Rm MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	r1Raw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v1.0"})
	r1 := e2eutil.ToolObject(t, r1Raw)
	rel1 := e2eutil.StringField(t, r1, "id")

	r2Raw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v2.0"})
	r2 := e2eutil.ToolObject(t, r2Raw)
	rel2 := e2eutil.StringField(t, r2, "id")

	// Add dependency.
	addRaw := s.CallTool("releases", map[string]any{
		"action": "add_dep", "release_id": rel2, "depends_on_release_id": rel1,
	})
	dep := e2eutil.ToolObject(t, addRaw)
	depID := e2eutil.StringField(t, dep, "id")

	// Remove it.
	removeRaw := s.CallTool("releases", map[string]any{
		"action": "remove_dep", "dependency_id": depID,
	})
	removeText := e2eutil.ToolText(t, removeRaw)
	if !strings.Contains(removeText, "deleted") {
		t.Errorf("remove response should contain 'deleted', got: %q", removeText)
	}

	// List should be empty.
	listRaw := s.CallTool("releases", map[string]any{
		"action": "list_deps", "release_id": rel2,
	})
	deps := e2eutil.ToolArray(t, listRaw)
	if len(deps) != 0 {
		t.Errorf("expected 0 deps after removal, got %d", len(deps))
	}
}

func TestMCP_ReleaseDeps_SelfDependencyError(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Rel Self MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	r1Raw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v1.0"})
	r1 := e2eutil.ToolObject(t, r1Raw)
	relSelf := e2eutil.StringField(t, r1, "id")

	raw := s.CallTool("releases", map[string]any{
		"action": "add_dep", "release_id": relSelf, "depends_on_release_id": relSelf,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("self-dependency should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "itself") {
		t.Errorf("error should mention 'itself', got: %+v", result.Content)
	}
}

func TestMCP_ReleaseDeps_CycleDetection(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Rel Cycle MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	// Create A, B, C.
	aRaw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v1.0"})
	a := e2eutil.ToolObject(t, aRaw)
	relA := e2eutil.StringField(t, a, "id")

	bRaw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v2.0"})
	b := e2eutil.ToolObject(t, bRaw)
	relB := e2eutil.StringField(t, b, "id")

	cRaw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v3.0"})
	c := e2eutil.ToolObject(t, cRaw)
	relC := e2eutil.StringField(t, c, "id")

	// A -> B -> C.
	s.CallTool("releases", map[string]any{"action": "add_dep", "release_id": relA, "depends_on_release_id": relB})
	s.CallTool("releases", map[string]any{"action": "add_dep", "release_id": relB, "depends_on_release_id": relC})

	// C -> A would create a cycle.
	raw := s.CallTool("releases", map[string]any{
		"action": "add_dep", "release_id": relC, "depends_on_release_id": relA,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("cycle-creating dependency should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "cycle") {
		t.Errorf("error should mention 'cycle', got: %+v", result.Content)
	}
}

func TestMCP_ReleaseDeps_CascadeDeleteRelease(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projRaw := s.CallTool("projects", map[string]any{"action": "create", "name": "Rel Cascade MCP"})
	proj := e2eutil.ToolObject(t, projRaw)
	pid := e2eutil.StringField(t, proj, "id")

	r1Raw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v1.0"})
	r1 := e2eutil.ToolObject(t, r1Raw)
	rel1 := e2eutil.StringField(t, r1, "id")

	r2Raw := s.CallTool("releases", map[string]any{"action": "create", "project_id": pid, "name": "v2.0"})
	r2 := e2eutil.ToolObject(t, r2Raw)
	rel2 := e2eutil.StringField(t, r2, "id")

	// rel2 depends on rel1.
	s.CallTool("releases", map[string]any{
		"action": "add_dep", "release_id": rel2, "depends_on_release_id": rel1,
	})

	// Delete rel1.
	s.CallTool("releases", map[string]any{"action": "delete", "id": rel1})

	// List deps for rel2 should be empty.
	listRaw := s.CallTool("releases", map[string]any{"action": "list_deps", "release_id": rel2})
	deps := e2eutil.ToolArray(t, listRaw)
	if len(deps) != 0 {
		t.Errorf("expected 0 deps after cascade delete, got %d", len(deps))
	}
}

func TestCrossMode_ReleaseDeps_CLICreateMCPVerify(t *testing.T) {
	// Use a single shared database for both CLI and MCP.
	db := filepath.Join(t.TempDir(), "shared-reldeps.db")

	// Create project + 2 releases via CLI.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Cross Mode Rel Dep")
	projectID := e2eutil.ExtractID(t, projOut)

	r1Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0")
	rel1 := e2eutil.ExtractID(t, r1Out)

	r2Out := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0")
	rel2 := e2eutil.ExtractID(t, r2Out)

	// Add dep via CLI: v2.0 depends on v1.0.
	_, _, err := e2eutil.RunCLI(t, db, "releases", "add_dep", "--release-id", rel2, "--depends-on-release-id", rel1)
	if err != nil {
		t.Fatalf("CLI add dep: %v", err)
	}

	// Start MCP and verify.
	s := e2eutil.StartMCP(t, db)
	listRaw := s.CallTool("releases", map[string]any{
		"action": "list_deps", "release_id": rel2,
	})
	deps := e2eutil.ToolArray(t, listRaw)

	if len(deps) != 1 {
		t.Fatalf("MCP should see 1 dep from CLI, got %d", len(deps))
	}
	if deps[0]["depends_on_release_id"] != rel1 {
		t.Errorf("MCP dep depends_on_release_id = %v, want %v", deps[0]["depends_on_release_id"], rel1)
	}
}
