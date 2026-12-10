package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPluginInstallRemove_OutputRoutesThroughInstallOutput pins the output-routing
// unification: the plugin install/remove user-facing status lines must be emitted
// through the package-level installOutput writer (as the asset-sync and
// lifecycle-notice paths already are), not straight to os.Stdout. Before the
// unification these lines used fmt.Printf and were invisible to installOutput, so
// tests had to special-case which lines were observable. Capturing installOutput
// must now see them.
//
// Mutation proof: reverting any of the unified calls back to fmt.Printf makes the
// corresponding buffer assertion fail (the line goes to os.Stdout, not the buffer).
func TestPluginInstallRemove_OutputRoutesThroughInstallOutput(t *testing.T) {
	// Sandbox HOME (so removePlugin resolves the user plugins dir) and cwd (so
	// findProjectRoot does not pick up a real .weft above the test tree).
	home := t.TempDir()
	t.Setenv("HOME", home)
	work := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	prevOut := installOutput
	buf := &bytes.Buffer{}
	installOutput = buf
	t.Cleanup(func() { installOutput = prevOut })

	// A manifest-only http plugin installs without building, so the test needs no
	// Go toolchain and no network.
	srcDir := t.TempDir()
	const manifest = `name: routed-plugin
version: 1.2.3
transport: http
endpoint: https://example.com
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	userPluginsDir := filepath.Join(home, ".weft", "plugins")
	if err := installFromLocal(srcDir, userPluginsDir, false, false); err != nil {
		t.Fatalf("installFromLocal: %v", err)
	}
	if got := buf.String(); !strings.Contains(got, `Installed plugin "routed-plugin"`) {
		t.Fatalf("install status must route through installOutput; captured = %q", got)
	}

	buf.Reset()
	if err := removePlugin("routed-plugin"); err != nil {
		t.Fatalf("removePlugin: %v", err)
	}
	if got := buf.String(); !strings.Contains(got, `Removed plugin "routed-plugin"`) {
		t.Fatalf("remove status must route through installOutput; captured = %q", got)
	}
}
