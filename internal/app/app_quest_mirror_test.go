package app

import (
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

// stubFirer is a no-op QuestFirer used to enable decoration in tests.
type stubFirer struct{}

func (stubFirer) Fire(mcp.QuestEvent) {}

func proxyTool(name string) mcp.Tool {
	return mcp.NewPluginProxyTool(name, name, map[string]any{"type": "object"}, nil, "tools", 0)
}

func TestDecorateQuestMirror_WrapsOnlyQuest(t *testing.T) {
	tools := []mcp.Tool{proxyTool("tasks"), proxyTool("quest"), proxyTool("releases")}

	out := decorateQuestMirror(tools, stubFirer{}, "s-1")

	for _, tool := range out {
		switch tool.Definition().Name {
		case "quest":
			if _, ok := tool.(*mcp.QuestMirrorTool); !ok {
				t.Fatalf("quest tool must be wrapped in QuestMirrorTool, got %T", tool)
			}
		default:
			if _, ok := tool.(*mcp.PluginProxyTool); !ok {
				t.Fatalf("non-quest tool %q must stay a plain proxy, got %T", tool.Definition().Name, tool)
			}
		}
	}
}

func TestDecorateQuestMirror_NilFirerIsPassThrough(t *testing.T) {
	tools := []mcp.Tool{proxyTool("quest")}

	out := decorateQuestMirror(tools, nil, "")

	if _, ok := out[0].(*mcp.PluginProxyTool); !ok {
		t.Fatalf("nil firer must leave quest undecorated, got %T", out[0])
	}
}

func TestDecorateQuestMirror_NoDoubleWrap(t *testing.T) {
	tools := []mcp.Tool{proxyTool("quest")}

	first := decorateQuestMirror(tools, stubFirer{}, "s-1")
	second := decorateQuestMirror(first, stubFirer{}, "s-1")

	wrapper, ok := second[0].(*mcp.QuestMirrorTool)
	if !ok {
		t.Fatalf("expected QuestMirrorTool, got %T", second[0])
	}
	if _, doubled := wrapper.Inner().(*mcp.QuestMirrorTool); doubled {
		t.Fatal("decorateQuestMirror must not double-wrap an already-decorated quest tool")
	}
}

func TestBuildQuestMirror_NotCloudReturnsNil(t *testing.T) {
	firer, strand := buildQuestMirror(false, t.TempDir(), nil)
	if firer != nil || strand != "" {
		t.Fatalf("non-cloud runtime must not build a quest mirror; got firer=%v strand=%q", firer, strand)
	}
}

func TestBuildQuestMirror_NoProjectRootReturnsNil(t *testing.T) {
	firer, strand := buildQuestMirror(true, "", nil)
	if firer != nil || strand != "" {
		t.Fatalf("empty project root must not build a quest mirror; got firer=%v strand=%q", firer, strand)
	}
}
