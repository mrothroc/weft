package mcp

import (
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestMCP_ProjectCreateGuidance drives the real MCP server's projects create
// tool and checks the public response's pattern_guidance: a new project's next
// step is a project-only task, and epic/release planning is optional.
func TestMCP_ProjectCreateGuidance(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	raw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Guidance Project",
	})
	e2eutil.AssertProjectCreateGuidance(t, e2eutil.ToolObject(t, raw))
}
