package app

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// TestAppNew_HigherPrecedenceProvider_NoLocalStorageHandler verifies that when
// a higher-precedence storage provider is installed, the bundled weft-local
// plugin does NOT serve the storage component. The embedded transport is gone;
// weft-local is a stdio subprocess (RecoverableTransport). Storage is handled
// by the higher-precedence (SourceProject) mock provider.
func TestAppNew_HigherPrecedenceProvider_NoEmbeddedStorageHandler(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectRoot := t.TempDir()
	writeMockCloudStoragePlugin(t, projectRoot)

	app := newTestApp(t, projectRoot)
	defer func() { _ = app.Close() }()

	cloudActive := app.PluginManager().ActiveComponentsFor("example-cloud")
	if !cloudActive["storage"] {
		t.Fatalf("mock example-cloud storage component was not activated")
	}

	// With a higher-precedence provider installed, weft-local must not serve storage.
	if active := app.PluginManager().ActiveComponentsFor("weft-local"); active["storage"] {
		t.Fatalf("weft-local storage component should not be active when a higher-precedence provider is installed")
	}

	// weft-local uses a RecoverableTransport (stdio subprocess), not an
	// EmbeddedTransport. Verify the transport type is correct.
	mp, ok := app.PluginManager().GetPlugin("weft-local")
	if ok && mp.Transport != nil {
		if _, isEmbedded := mp.Transport.(*plugin.EmbeddedTransport); isEmbedded {
			t.Fatal("weft-local must not use EmbeddedTransport after embedded transport removal")
		}
	}
}

// TestAppNew_LocalMode_HigherPrecedenceProviderOwnsStorage verifies the
// precedence-only contract (the precedence-only release): when a
// higher-precedence storage provider is installed (the project-local mock
// example-cloud, SourceProject) it owns the storage component regardless of mode,
// and the embedded weft-local does NOT. Deployment mode no longer gates
// eligibility, so this holds even in "local" mode where the former
// mode-activation rules would have left the cloud plugin dormant.
//
// The "weft-local serves storage when it is the sole provider" half of the
// contract is covered by TestAppNew_SoleProvider_EmbeddedStorageActive below.
func TestAppNew_HigherPrecedenceProviderOwnsStorage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectRoot := t.TempDir()
	writeMockCloudStoragePlugin(t, projectRoot)

	app := newTestApp(t, projectRoot)
	defer func() { _ = app.Close() }()

	if active := app.PluginManager().ActiveComponentsFor("example-cloud"); !active["storage"] {
		t.Fatalf("project-local example-cloud (SourceProject) should own storage by precedence in every mode; got none active")
	}
	if active := app.PluginManager().ActiveComponentsFor("weft-local"); active["storage"] {
		t.Fatalf("weft-local storage must NOT be active when a higher-precedence storage provider is installed")
	}
}

// TestAppNew_SoleProvider_EmbeddedStorageActive verifies that when weft-local
// is the sole storage provider it serves the storage component. The embedded
// transport is gone; weft-local is a stdio subprocess and the storage
// component is activated via the stdio plugin's storage handler. Host-installed
// plugins are disabled (hermeticDiskPlugins includes example-cloud) so
// weft-local is unambiguously the highest-precedence storage provider.
func TestAppNew_SoleProvider_EmbeddedStorageActive(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	projectRoot := t.TempDir()

	resolved := &config.ResolvedConfig{
		Config:      &config.Config{PluginsDisabled: hermeticDiskPlugins},
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
	}
	app, err := New(filepath.Join(projectRoot, "weft-test.db"), projectRoot, resolved, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	defer func() { _ = app.Close() }()

	if active := app.PluginManager().ActiveComponentsFor("weft-local"); !active["storage"] {
		t.Fatalf("weft-local storage component should be active when it is the sole provider")
	}

	// weft-local uses a RecoverableTransport (stdio subprocess), not an
	// EmbeddedTransport. Verify the transport type is correct.
	mp, ok := app.PluginManager().GetPlugin("weft-local")
	if ok && mp.Transport != nil {
		if _, isEmbedded := mp.Transport.(*plugin.EmbeddedTransport); isEmbedded {
			t.Fatal("weft-local must not use EmbeddedTransport after embedded transport removal")
		}
	}
}

func newTestApp(t *testing.T, projectRoot string) *App {
	t.Helper()
	resolved := &config.ResolvedConfig{
		Config:      &config.Config{},
		Scope:       config.ScopeProject,
		ProjectRoot: projectRoot,
	}

	app, err := New(filepath.Join(projectRoot, "weft-test.db"), projectRoot, resolved, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return app
}

func writeMockCloudStoragePlugin(t *testing.T, projectRoot string) {
	t.Helper()
	pluginDir := filepath.Join(projectRoot, ".weft", "plugins", "example-cloud")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	manifest := `name: example-cloud
version: 1.0.0
description: Mock cloud storage plugin
transport: http
endpoint: http://127.0.0.1:1
components:
  storage:
    enabled: true
    activate_when: {}
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}
