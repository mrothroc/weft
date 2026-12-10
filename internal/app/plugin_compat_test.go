package app

import (
	"errors"
	"reflect"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

func TestCompat_FixturePluginAddsTool_NoCoreEdits(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: "widget-tracker",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"patterns": &plugin.Component{Enabled: true},
			}),
			Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
				Name:        "widgets",
				Description: "Widget tracker fixture",
				Schema:      inlineActionSchema("create", "list"),
			}}},
		},
		Source: plugin.SourceUser,
	}, stubTransport{})

	snap := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile(local): %v", err)
	}

	selected := SelectActiveBundleTools(pm)
	if len(selected) != 1 {
		t.Fatalf("selected tools = %d, want 1", len(selected))
	}
	if selected[0].Name != "widgets" {
		t.Fatalf("tool name = %q, want widgets", selected[0].Name)
	}
	if selected[0].OwnerPlugin != "widget-tracker" {
		t.Fatalf("OwnerPlugin = %q, want widget-tracker", selected[0].OwnerPlugin)
	}
	if !reflect.DeepEqual(actionEnumFromSchema(t, selected[0].Schema), []string{"create", "list"}) {
		t.Fatalf("action enum = %v, want [create list]", actionEnumFromSchema(t, selected[0].Schema))
	}

	ownership := pm.OwnershipSnapshot()
	owner, ok := pm.GetPlugin("widget-tracker")
	if !ok {
		t.Fatal("widget-tracker was not loaded")
	}
	if ownsTools, _ := pluginToolOwnership(owner.Discovered.Manifest, ownership); !ownsTools {
		t.Fatalf("widget-tracker has no tool ownership in %v", ownership)
	}

	names := toolNamesFromMCP(loadOwnerGatedBundleTools(pm, nil))
	if len(names) != 1 || names[0] != "widgets" {
		t.Fatalf("MCP catalog names = %v, want [widgets]", names)
	}
}

func TestCompat_SchemaPath_LoadedViaReadFile(t *testing.T) {
	const schemaPath = "schemas/samples.json"
	bundle := &plugin.Bundle{Tools: []plugin.BundleTool{{
		Name:        "samples",
		Description: "Sample fixture",
		SchemaPath:  schemaPath,
	}}}

	var paths []string
	readFile := func(path string) ([]byte, error) {
		paths = append(paths, path)
		return []byte(`{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["record"]}}}`), nil
	}
	selected := selectBundleTools(bundle, "sample-provider", 0, readFile, stubTransport{})
	if !reflect.DeepEqual(paths, []string{schemaPath}) {
		t.Fatalf("ReadFile paths = %v, want [%s]", paths, schemaPath)
	}
	if len(selected) != 1 {
		t.Fatalf("selected tools = %d, want 1", len(selected))
	}
	if selected[0].Schema == nil {
		t.Fatal("selected schema is nil")
	}
	if got := selected[0].Schema["type"]; got != "object" {
		t.Fatalf("schema type = %#v, want object", got)
	}

	paths = nil
	failingReadFile := func(path string) ([]byte, error) {
		paths = append(paths, path)
		return nil, errors.New("schema unavailable")
	}
	selected = selectBundleTools(bundle, "sample-provider", 0, failingReadFile, stubTransport{})
	if !reflect.DeepEqual(paths, []string{schemaPath}) {
		t.Fatalf("failing ReadFile paths = %v, want [%s]", paths, schemaPath)
	}
	if len(selected) != 0 {
		t.Fatalf("read failure selected tools = %d, want 0", len(selected))
	}

	paths = nil
	invalidReadFile := func(path string) ([]byte, error) {
		paths = append(paths, path)
		return []byte(`{"type":`), nil
	}
	selected = selectBundleTools(bundle, "sample-provider", 0, invalidReadFile, stubTransport{})
	if !reflect.DeepEqual(paths, []string{schemaPath}) {
		t.Fatalf("invalid-json ReadFile paths = %v, want [%s]", paths, schemaPath)
	}
	if len(selected) != 0 {
		t.Fatalf("invalid JSON selected tools = %d, want 0", len(selected))
	}
}

func inlineActionSchema(actions ...string) map[string]any {
	enum := make([]any, 0, len(actions))
	for _, action := range actions {
		enum = append(enum, action)
	}
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{
				"type": "string",
				"enum": enum,
			},
		},
	}
}

func actionEnumFromSchema(t *testing.T, schema map[string]any) []string {
	t.Helper()
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties = %T", schema["properties"])
	}
	action, ok := props["action"].(map[string]any)
	if !ok {
		t.Fatalf("action property = %T", props["action"])
	}
	raw, ok := action["enum"].([]any)
	if !ok {
		t.Fatalf("action enum = %T", action["enum"])
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok || s == "" {
			t.Fatalf("action enum value = %#v", v)
		}
		out = append(out, s)
	}
	return out
}
