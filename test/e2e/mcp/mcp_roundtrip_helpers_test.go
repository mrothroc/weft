package mcp

import (
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// assertMCPDeleteRoundTrip shares the wire-level delete contract across entities.
func assertMCPDeleteRoundTrip(t *testing.T, tool, nameField, name string) {
	t.Helper()
	s := e2eutil.StartMCP(t, e2eutil.MCPDB(t))
	project := e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{
		"action": "create", "name": "Delete " + tool + " project",
	}))
	created := e2eutil.ToolObject(t, s.CallTool(tool, map[string]any{
		"action": "create", "project_id": e2eutil.StringField(t, project, "id"), nameField: name,
	}))
	id := e2eutil.StringField(t, created, "id")

	text := e2eutil.ToolText(t, s.CallTool(tool, map[string]any{"action": "delete", "id": id}))
	if !strings.Contains(text, "deleted") {
		t.Errorf("%s delete response should contain 'deleted', got: %q", tool, text)
	}
	result := e2eutil.ParseToolResult(t, s.CallTool(tool, map[string]any{"action": "get", "id": id}))
	if !result.IsError {
		t.Fatalf("get deleted %s should have isError=true", tool)
	}
}

// assertMCPDependencyDirection checks both perspectives on a directed edge.
func assertMCPDependencyDirection(t *testing.T, tool, nameField, idField, dependencyField, direction string) {
	t.Helper()
	s := e2eutil.StartMCP(t, e2eutil.MCPDB(t))
	project := e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{
		"action": "create", "name": tool + " " + direction + " project",
	}))
	pid := e2eutil.StringField(t, project, "id")
	create := func(name string) string {
		t.Helper()
		entity := e2eutil.ToolObject(t, s.CallTool(tool, map[string]any{
			"action": "create", "project_id": pid, nameField: name,
		}))
		return e2eutil.StringField(t, entity, "id")
	}
	dependent, prerequisite := create("Dependent"), create("Prerequisite")
	s.CallTool(tool, map[string]any{
		"action": "add_dep", idField: dependent, dependencyField: prerequisite,
	})

	queryID, resultField, want := dependent, dependencyField, prerequisite
	switch direction {
	case "blocked_by":
		// The dependent lists its prerequisite.
	case "blocks":
		queryID, resultField, want = prerequisite, idField, dependent
	default:
		t.Fatalf("unsupported dependency direction %q", direction)
	}
	deps := e2eutil.ToolArray(t, s.CallTool(tool, map[string]any{
		"action": "list_deps", idField: queryID, "direction": direction,
	}))
	if len(deps) != 1 {
		t.Fatalf("expected 1 %s dep in %s direction, got %d", tool, direction, len(deps))
	}
	if deps[0][resultField] != want {
		t.Errorf("%s %s dep %s = %v, want %v", tool, direction, resultField, deps[0][resultField], want)
	}
}
