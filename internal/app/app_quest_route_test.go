package app

import (
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

func TestApp_MCPCatalog_QuestRoutesThroughProxyNotBuiltin(t *testing.T) {
	a := &App{
		authTool:    mcp.NewAuthTool(nil, "", nil),
		docsTool:    mcp.NewDocsTool(""),
		daemonTool:  mcp.NewDaemonTool(nil),
		coreTools:   []mcp.Tool{mcp.NewConfigTool(nil, "")},
		pluginTools: []mcp.Tool{mcp.NewPluginProxyTool("quest", "Cognitive focus tracking", map[string]any{"type": "object"}, nil, "tools", 0)},
	}

	questTools := 0
	for _, tool := range a.MCPTools() {
		if tool == nil {
			t.Fatal("MCPTools() returned a nil tool; host platform tools must not include a removed builtin quest slot")
		}
		if tool.Definition().Name != "quest" {
			continue
		}
		questTools++
		// The quest tool must be plugin-proxy backed after the host builtin
		// removal. It may be wrapped by the host-owned QuestMirrorTool
		// decorator (cloud activity mirroring); in that case the inner tool
		// must still be the proxy — never a host builtin.
		assertQuestProxyBacked(t, tool)
	}
	if questTools > 1 {
		t.Fatalf("MCPTools() returned %d quest tools, want at most one proxy-backed quest tool", questTools)
	}
}

// assertQuestProxyBacked fails the test unless tool is the quest PluginProxyTool
// or a QuestMirrorTool wrapping it.
func assertQuestProxyBacked(t *testing.T, tool mcp.Tool) {
	t.Helper()
	switch v := tool.(type) {
	case *mcp.PluginProxyTool:
		return
	case *mcp.QuestMirrorTool:
		if _, ok := v.Inner().(*mcp.PluginProxyTool); !ok {
			t.Fatalf("quest mirror decorator must wrap a plugin proxy; got inner %T", v.Inner())
		}
	default:
		t.Fatalf("quest MCP tool must be plugin-proxy backed after host builtin removal; got %T", tool)
	}
}
