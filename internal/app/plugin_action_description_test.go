package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestPluginActionDescriptionAdmissionRejectsOnlyInvalidTool(t *testing.T) {
	invalid := map[string]any{
		"properties": map[string]any{"action": map[string]any{"enum": []any{"open"}}},
		"oneOf": []any{map[string]any{
			"properties": map[string]any{"action": map[string]any{"const": "open"}},
			"if":         map[string]any{"required": []any{"flag"}},
		}},
	}
	bundle := &plugin.Bundle{Tools: []plugin.BundleTool{
		{Name: "invalid", Description: "Invalid guidance", Schema: invalid, SchemaPath: "schemas/invalid.json"},
		{Name: "healthy", Description: "Healthy guidance", Schema: inlineSchema()},
	}}
	var logs bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prior) })
	selected, rejected := selectBundleToolsWithRejections(bundle, "owner", "/fixture/owner", 4, nil, stubTransport{})
	if len(selected) != 1 || selected[0].Name != "healthy" || len(rejected) != 1 {
		t.Fatalf("invalid tool not isolated: selected=%v rejected=%v", toolNamesFromActive(selected), rejected)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR"`) || !strings.Contains(rejected[0].Reason, "/oneOf/0/if") {
		t.Fatalf("rejection not loud/path-specific: %s %v", logs.String(), rejected)
	}
	fallback := ActiveBundleTool{Name: "invalid", OwnerPlugin: "lower", SourceRank: 1, Schema: inlineSchema(), Transport: stubTransport{}}
	final := finalizeBundleTools(append(selected, fallback), rejected, nil, nil)
	found := false
	for _, route := range final {
		if route.Name != "invalid" {
			continue
		}
		found = true
		if route.Blocked == nil || !strings.Contains(route.Blocked.Reason, "/oneOf/0/if") {
			t.Fatalf("silent lower-provider fallback: %+v", route)
		}
	}
	if !found {
		t.Fatal("rejected tool \"invalid\" missing from final routes: a dropped route would hide the fallback check")
	}
}
