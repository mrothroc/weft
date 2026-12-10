package mcp_test

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
)

func newConfigToolWithKeys(t *testing.T) (*mcp.ConfigTool, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write empty project config: %v", err)
	}
	resolved := &config.ResolvedConfig{
		Config:      config.Default(),
		Scope:       config.ScopeProject,
		ConfigPath:  filepath.Join(root, ".weft", "config.json"),
		ProjectRoot: root,
	}
	ks := config.NewKeySet([]config.PluginKeySpec{
		{Name: "acme.enabled", Type: config.PluginKeyBool},
	})
	return mcp.NewConfigTool(resolved, root, ks), root
}

// TestConfigSetPluginKeyRoundTrips proves the MCP wiring for a plugin-contributed
// key: a tool whose KeySet declares acme.enabled accepts set,
// reports it on get, lists it, and unsets it.
func TestConfigSetPluginKeyRoundTrips(t *testing.T) {
	tool, _ := newConfigToolWithKeys(t)
	const key = "acme.enabled"

	setResult := callConfigTool(t, tool, map[string]any{
		"action": "set", "key": key, "value": "false",
	})
	if setResult.IsError {
		t.Fatalf("set rejected declared key: %s", configResultText(t, setResult))
	}
	if got := configResultObject(t, setResult)["value"]; got != false {
		t.Errorf("set value = %v, want false", got)
	}

	getResult := callConfigTool(t, tool, map[string]any{"action": "get", "key": key})
	if getResult.IsError {
		t.Fatalf("get rejected declared key: %s", configResultText(t, getResult))
	}
	if got := configResultObject(t, getResult)["value"]; got != false {
		t.Errorf("get value = %v, want false", got)
	}

	listResult := callConfigTool(t, tool, map[string]any{"action": "list"})
	if _, present := configResultObject(t, listResult)[key]; !present {
		t.Errorf("list output missing %q", key)
	}

	unsetResult := callConfigTool(t, tool, map[string]any{"action": "unset", "key": key})
	if got := configResultObject(t, unsetResult)["removed"]; got != true {
		t.Errorf("unset removed = %v, want true", got)
	}
}

// TestConfigSetPluginKeyTypeMismatch proves a non-bool value for a bool plugin
// key is rejected on the MCP surface.
func TestConfigSetPluginKeyTypeMismatch(t *testing.T) {
	tool, _ := newConfigToolWithKeys(t)
	result := callConfigTool(t, tool, map[string]any{
		"action": "set", "key": "acme.enabled", "value": "notabool",
	})
	if !result.IsError {
		t.Fatal("set accepted a non-bool for a bool plugin key; want rejection")
	}
}
