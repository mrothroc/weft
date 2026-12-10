package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedProjectPlugin writes a synthetic project-local plugin manifest declaring a
// benign config key so DiscoverAllIncludingDisabled (SourceProject) surfaces
// it to configKeySet, even when the plugin is disabled.
// The key gates nothing; it exists purely to exercise the CLI wiring for
// plugin-contributed config keys end-to-end without shipping anything in a real
// plugin manifest.
func seedProjectPlugin(t *testing.T, project string) {
	t.Helper()
	dir := filepath.Join(project, ".weft", "plugins", "acme-demo")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "acme-demo"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write plugin binary: %v", err)
	}
	manifest := "name: acme-demo\n" +
		"version: 1.0.0\n" +
		"transport: stdio\n" +
		"binary: bin/acme-demo\n" +
		"components:\n" +
		"  storage:\n" +
		"    enabled: true\n" +
		"config_keys:\n" +
		"  - name: acme.enabled\n" +
		"    type: bool\n" +
		"    description: \"benign demo key\"\n" +
		"  - name: acme.roots\n" +
		"    type: string_list\n" +
		"    description: \"benign demo string-list key\"\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

// TestConfigSet_PluginContributedKey_RoundTrips proves the CLI wiring for a
// plugin-contributed config key end-to-end: a project-local plugin declares
// acme.enabled, so `config set` persists it and `config get` / `config list`
// report it. This is the acceptance-criterion round-trip with a benign key.
func TestConfigSet_PluginContributedKey_RoundTrips(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	seedProjectPlugin(t, project)

	const key = "acme.enabled"

	if err := runConfigSet(t, false, key, "false"); err != nil {
		t.Fatalf("config set %s false: unexpected error %v", key, err)
	}

	getOut, err := captureConfigStdout(t, func() error {
		bindProcessProject(t)
		return configGetCmd.RunE(configGetCmd, []string{key})
	})
	if err != nil {
		t.Fatalf("config get %s: %v", key, err)
	}
	if !strings.Contains(getOut, "false") {
		t.Errorf("config get %s = %q, want it to contain false", key, getOut)
	}

	listOut, err := captureConfigStdout(t, func() error {
		return configListCmd.RunE(configListCmd, nil)
	})
	if err != nil {
		t.Fatalf("config list: %v", err)
	}
	if !strings.Contains(listOut, key) {
		t.Errorf("config list output missing %q; got:\n%s", key, listOut)
	}
}

// TestConfigSet_PluginKey_TypeMismatchRejected proves a value that does not match
// the declared type (bool) is rejected at the CLI.
func TestConfigSet_PluginKey_TypeMismatchRejected(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	seedProjectPlugin(t, project)
	err := runConfigSet(t, false, "acme.enabled", "notabool")
	if err == nil || !strings.Contains(err.Error(), "invalid boolean value") {
		t.Fatalf("config set acme.enabled notabool: err = %v, want invalid boolean value", err)
	}
}

// TestConfigUnset_PluginKey proves a plugin key can be unset via the CLI.
func TestConfigUnset_PluginKey(t *testing.T) {
	_, project := withConfigCommandTestEnv(t)
	seedProjectPlugin(t, project)
	const key = "acme.enabled"
	if err := runConfigSet(t, false, key, "false"); err != nil {
		t.Fatalf("seed set: %v", err)
	}
	if err := runConfigUnset(t, false, key); err != nil {
		t.Fatalf("config unset %s: %v", key, err)
	}
}
