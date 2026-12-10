package mcp

import (
	"context"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

type actionGateRecordingTool struct {
	name    string
	actions []string
	calls   int
}

func (t *actionGateRecordingTool) Definition() gomcp.Tool {
	return gomcp.NewTool(t.name,
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Enum(t.actions...),
		),
	)
}

func (t *actionGateRecordingTool) Handle(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	t.calls++
	return gomcp.NewToolResultText(`{"ok":true}`), nil
}

func TestActionCapabilityGateRejectsGatedActionBeforeDispatch(t *testing.T) {
	manifest := BuildCapabilityGatingManifest(&plugin.PluginVocabularyMetadata{
		ActionCapabilities: map[string]string{
			"hybrid.open":   "",
			"hybrid.locked": "hybrid:admin",
		},
	})
	installCapabilityGatingManifestForTest(t, manifest)

	reg := capability.New()
	tool := &actionGateRecordingTool{
		name:    "hybrid",
		actions: []string{"open", "locked"},
	}

	visible := ToolsForCapabilities([]Tool{tool}, reg)
	if len(visible) != 1 || visible[0].Definition().Name != "hybrid" {
		t.Fatalf("visible tools = %v, want hybrid visible because one action is ungated", visible)
	}

	handler := composeToolHandlerDecorators(tool, nil, nil, nil, reg)

	allowed, err := handler(context.Background(), callToolRequest("hybrid", "open"))
	if err != nil {
		t.Fatalf("open action returned go error: %v", err)
	}
	if allowed == nil || allowed.IsError {
		t.Fatalf("open action result = %#v, want non-error", allowed)
	}
	assertFreshness(t, allowed, "disabled")
	if tool.calls != 1 {
		t.Fatalf("handler calls after open = %d, want 1", tool.calls)
	}

	blocked, err := handler(context.Background(), callToolRequest("hybrid", "locked"))
	if err != nil {
		t.Fatalf("locked action returned go error: %v", err)
	}
	if blocked == nil || !blocked.IsError {
		t.Fatalf("locked action result = %#v, want tool error", blocked)
	}
	assertFreshness(t, blocked, "disabled")
	text := blocked.Content[0].(gomcp.TextContent).Text
	if !strings.Contains(text, "requires") || !strings.Contains(text, "hybrid:admin") {
		t.Fatalf("locked action error = %q, want requires + capability name", text)
	}
	if tool.calls != 1 {
		t.Fatalf("handler calls after locked = %d, want still 1", tool.calls)
	}
}

func TestMissingVocabularyGateMatchesAdvertising(t *testing.T) {
	coreGateResetGlobals(t)
	InitCapabilityGatingManifest(nil)

	reg := capability.New()
	cases := []struct {
		tool   Tool
		action string
		allow  bool
	}{
		{NewQuestMirrorTool(NewPluginProxyTool("quest", "", nil, nil, "", 0, WithCoreOwnedTool()), nil, ""), "new", true},
		{&DaemonTool{}, "status", true},
		{NewPluginProxyTool("fixture_plugin", "", nil, nil, "", 0), "read", false},
	}
	for _, tt := range cases {
		name := tt.tool.Definition().Name
		t.Run(name, func(t *testing.T) {
			called := false
			handler := wrapToolHandlerWithActionCapabilityGate(tt.tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
				called = true
				return gomcp.NewToolResultText("called"), nil
			}, reg)
			result, err := handler(t.Context(), callToolRequest(name, tt.action))
			if err != nil || result == nil || result.IsError == tt.allow || called != tt.allow {
				t.Errorf("live gate called=%v, result=%+v, err=%v, want allowed=%v", called, result, err, tt.allow)
			}
			visible := len(ToolsForCapabilities([]Tool{tt.tool}, reg)) == 1
			if visible != tt.allow {
				t.Errorf("tool advertised=%v, want %v", visible, tt.allow)
			}
			if err := CheckGateWithRegistry(tt.tool, tt.action, reg); (err == nil) != tt.allow {
				t.Errorf("CheckGateWithRegistry(%s.%s) = %v, want allowed=%v", name, tt.action, err, tt.allow)
			}
		})
	}
}

func callToolRequest(toolName, action string) gomcp.CallToolRequest {
	req := gomcp.CallToolRequest{}
	req.Params.Name = toolName
	req.Params.Arguments = map[string]any{"action": action}
	return req
}

func installCapabilityGatingManifestForTest(t *testing.T, manifest map[string]CapGateEntry) {
	t.Helper()

	capabilityGatingManifestMu.Lock()
	previousReady := capabilityGatingManifestReady
	previousMissing := capabilityVocabularyMissing
	capabilityVocabularyMissing = false
	previousCache := capabilityGatingManifestCache
	capabilityGatingManifestReady = true
	capabilityGatingManifestCache = manifest
	capabilityGatingManifestMu.Unlock()

	t.Cleanup(func() {
		capabilityGatingManifestMu.Lock()
		capabilityGatingManifestReady = previousReady
		capabilityVocabularyMissing = previousMissing
		capabilityGatingManifestCache = previousCache
		capabilityGatingManifestMu.Unlock()
	})
}
