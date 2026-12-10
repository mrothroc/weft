package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/testutil/gotestenv"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

func TestDiscoveredManifestPluginActivatesFromConfig(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())

	projectRoot := t.TempDir()
	pluginName := "mock-pattern-plugin"
	processName := "mock-flow"

	pluginBinary := buildPatternPluginBinary(t, pluginName)
	writeMockPatternPlugin(t, projectRoot, pluginName, pluginBinary)

	resolved := &config.ResolvedConfig{
		Config: &config.Config{
			Process: processName,
			Plugins: map[string]config.PluginConfig{
				pluginName: {"patterns": true},
			},
		},
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
	}

	app, err := New(filepath.Join(projectRoot, "test.db"), projectRoot, resolved, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	defer func() { _ = app.Close() }()

	mp, ok := app.PluginManager().GetPlugin(pluginName)
	if !ok {
		t.Fatalf("plugin %q was not discovered", pluginName)
	}
	if mp.State != "active" {
		t.Fatalf("plugin state = %q, want active", mp.State)
	}
	if !mp.ActiveComps["patterns"] {
		t.Fatalf("plugin %q patterns component was not activated from config", pluginName)
	}

	if mp.Discovered.Source != plugin.SourceProject {
		t.Fatalf("plugin source = %q, want %q", mp.Discovered.Source, plugin.SourceProject)
	}
	if owner, ok := app.PluginManager().OwnerForComponent("patterns"); !ok || owner != pluginName {
		t.Fatalf("patterns owner = %q (recorded=%v), want %q", owner, ok, pluginName)
	}
}

func writeMockPatternPlugin(t *testing.T, projectRoot, pluginName, binaryPath string) {
	t.Helper()

	pluginDir := filepath.Join(projectRoot, ".weft", "plugins", pluginName)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}

	manifest := `name: ` + pluginName + `
version: 1.0.0
description: Mock plugin used to verify manifest-driven activation
transport: stdio
binary: ` + binaryPath + `
components:
  patterns:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

func buildPatternPluginBinary(t *testing.T, pluginName string) string {
	t.Helper()

	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "mock-pattern-plugin")

	program := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}

		switch msg["type"] {
		case "init":
			resp := map[string]any{
				"type":             "init_response",
				"name":             "` + pluginName + `",
				"version":          "1.0.0",
				"components":       []string{"patterns"},
				"protocol_version": "1.0",
			}
			writeJSON(resp)
		case "shutdown":
			return
		}
	}
}

func writeJSON(v any) {
	data, _ := json.Marshal(v)
	fmt.Println(string(data))
}
`

	if err := os.WriteFile(src, []byte(program), 0o644); err != nil {
		t.Fatalf("write plugin source: %v", err)
	}

	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = gotestenv.NoTelemetry(t, os.Environ(), os.Getenv("HOME"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build mock plugin: %v\n%s", err, output)
	}

	return bin
}
