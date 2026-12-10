package mcp_test

import (
	"context"
	"path/filepath"
	"testing"

	"encoding/json"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

func TestSelectedPluginIdentityReachesMCPTools(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(root, "runtime"))
	t.Setenv("WEFT_DB", "")
	resolved := &config.ResolvedConfig{Config: &config.Config{}, Scope: config.ScopeUser}
	a, err := app.NewWithContext(context.Background(), filepath.Join(root, "store.db"), root, resolved, nil, "", "", capability.New(), false, true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	var selected plugin.ServingPluginIdentity
	for _, route := range a.ActiveBundleTools() {
		if route.Name == "ping" {
			selected = route.ServingIdentity
		}
	}
	if selected.ID != "weft-local" || selected.Origin != "bundled" || selected.Version == "" {
		t.Fatalf("invalid selected route identity: %+v", selected)
	}
	found := false
	for _, tool := range a.MCPTools() {
		if tool != nil && tool.Definition().Name == "ping" {
			found = true
			req := gomcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"action": "status"}
			result, err := tool.Handle(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(result)
			var wire struct {
				Meta struct {
					Serving plugin.ServingPluginIdentity `json:"serving_plugin"`
				} `json:"_meta"`
			}
			if err = json.Unmarshal(encoded, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.Meta.Serving != selected {
				t.Fatalf("MCP identity=%+v selected=%+v", wire.Meta.Serving, selected)
			}
		}
	}
	if !found {
		t.Fatal("no selected proxy in MCPTools")
	}
}
