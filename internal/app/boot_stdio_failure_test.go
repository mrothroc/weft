package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/gotestenv"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

func TestBootStdio_MissingBinary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectRoot := t.TempDir()
	pluginName := "test-missing-binary"
	writeStdioPluginManifest(t, projectRoot, pluginName, "/tmp/does-not-exist-weft-test-binary")

	dbPath := filepath.Join(t.TempDir(), "weft.db")
	pr := initPlugins(t.Context(), dbPath, projectRoot, bootStdioTestConfig(), "", capability.New(), nil)
	cleanupPluginResult(t, pr)

	mp, ok := pr.pluginMgr.GetPlugin(pluginName)
	if !ok {
		t.Fatalf("plugin %q was not registered", pluginName)
	}
	if mp.State != plugin.StateFailed {
		t.Fatalf("plugin state = %q, want StateFailed", mp.State)
	}
	if mp.Error == nil {
		t.Fatal("plugin.Error is nil, want non-nil")
	}
}

func TestBootStdio_HandshakeTimeout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectRoot := t.TempDir()
	pluginName := "test-handshake-timeout"
	bin := buildHangingPluginBinary(t)
	writeStdioPluginManifest(t, projectRoot, pluginName, bin)

	dbPath := filepath.Join(t.TempDir(), "weft.db")
	pr := initPlugins(t.Context(), dbPath, projectRoot, bootStdioTestConfig(), "", capability.New(), nil)
	cleanupPluginResult(t, pr)

	mp, ok := pr.pluginMgr.GetPlugin(pluginName)
	if !ok {
		t.Fatalf("plugin %q was not registered", pluginName)
	}
	if mp.State != plugin.StateFailed {
		t.Fatalf("plugin state = %q, want StateFailed", mp.State)
	}
	if !errors.Is(mp.Error, plugin.ErrHandshakeTimeout) {
		t.Fatalf("plugin.Error = %v, want wrapping ErrHandshakeTimeout", mp.Error)
	}
}

func TestBootStdio_CrashDuringHandshake(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectRoot := t.TempDir()
	pluginName := "test-crash-handshake"
	bin := buildImmediateExitPluginBinary(t)
	writeStdioPluginManifest(t, projectRoot, pluginName, bin)

	dbPath := filepath.Join(t.TempDir(), "weft.db")
	pr := initPlugins(t.Context(), dbPath, projectRoot, bootStdioTestConfig(), "", capability.New(), nil)
	cleanupPluginResult(t, pr)

	mp, ok := pr.pluginMgr.GetPlugin(pluginName)
	if !ok {
		t.Fatalf("plugin %q was not registered", pluginName)
	}
	if mp.State != plugin.StateFailed {
		t.Fatalf("plugin state = %q, want StateFailed", mp.State)
	}
	if !errors.Is(mp.Error, plugin.ErrPluginEOF) {
		t.Fatalf("plugin.Error = %v, want wrapping ErrPluginEOF", mp.Error)
	}
}

func TestBootStdio_UsesMaterializedBundledPlugin(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	cacheRoot := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", cacheRoot)

	projectRoot := t.TempDir()
	bundledName := bundledBootManifestName(t)
	// Since v10 P3, bundled plugins take precedence over embedded stubs —
	// the embedded in-process transport has been removed. An embedded stub
	// with the same name must NOT suppress the bundled binary; the bundled
	// version must always win.

	dbPath := filepath.Join(t.TempDir(), "weft.db")
	reg := capability.New()
	pr := initPlugins(t.Context(), dbPath, projectRoot, &config.Config{}, "", reg, nil)
	cleanupPluginResult(t, pr)

	if err := registerManifestCapabilitiesByOwnership(pr.pluginMgr, reg); err != nil {
		t.Fatal(err)
	}
	if !reg.Has(daemonproto.CapabilityGitLandV1) {
		t.Fatal("stdio boot lost the reconciled Git provider capability")
	}
	mp, ok := pr.pluginMgr.GetPlugin(bundledName)
	if !ok {
		t.Fatalf("bundled plugin %q was not loaded", bundledName)
	}
	if mp.Discovered.Source == plugin.SourceEmbedded {
		t.Fatalf("bundled plugin %q loaded as SourceEmbedded, want SourceBundled (v10 P3: embedded no longer has runtime)", bundledName)
	}
	if mp.Discovered.Source != plugin.SourceBundled {
		t.Fatalf("bundled plugin %q source = %q, want SourceBundled", bundledName, mp.Discovered.Source)
	}
	if mp.Transport != nil {
		if _, isRecoverable := mp.Transport.(*plugin.RecoverableTransport); !isRecoverable {
			t.Fatalf("plugin %q transport is %T, want *plugin.RecoverableTransport", bundledName, mp.Transport)
		}
	}
}

func bootStdioTestConfig() *config.Config {
	return &config.Config{
		PluginsDisabled: []string{"weft-local", "weft-platform", "weft-sdlc"},
	}
}

func cleanupPluginResult(t *testing.T, pr pluginResult) {
	t.Helper()
	t.Cleanup(func() {
		for _, hb := range pr.heartbeats {
			if hb != nil {
				hb.Stop()
			}
		}
		if pr.pluginMgr != nil {
			_ = pr.pluginMgr.Close()
		}
	})
}

func writeStdioPluginManifest(t *testing.T, projectRoot, pluginName, binaryPath string, component ...string) {
	t.Helper()
	pluginDir := filepath.Join(projectRoot, ".weft", "plugins", pluginName)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	// The gates component declares activate_when so it is a legitimate owned
	// runtime component under precedence-only Reconcile (boot only spawns
	// plugins that win >=1 component). An enabled-but-silent component is
	// invisible to ownership-based boot by design and would never spawn — so
	// the handshake-failure path under test would not be exercised.
	selectedComponent := "gates"
	if len(component) > 0 {
		selectedComponent = component[0]
	}
	manifest := "name: " + pluginName + "\nversion: 1.0.0\ntransport: stdio\nbinary: " + binaryPath + "\ncomponents:\n  " + selectedComponent + ":\n    enabled: true\n    activate_when:\n      mode: \"*\"\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

func buildHangingPluginBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "hanging-plugin")
	program := `package main
import "time"
func main() { time.Sleep(10 * time.Minute) }
`
	if err := os.WriteFile(src, []byte(program), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = gotestenv.NoTelemetry(t, os.Environ(), os.Getenv("HOME"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func buildImmediateExitPluginBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "exit-plugin")
	program := "package main\nfunc main() {}\n"
	if err := os.WriteFile(src, []byte(program), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = gotestenv.NoTelemetry(t, os.Environ(), os.Getenv("HOME"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func TestNewWithContext_PluginStartupFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*testing.T) string
		cause error
	}{
		{"exit", buildImmediateExitPluginBinary, plugin.ErrPluginEOF},
		{"timeout", buildHangingPluginBinary, plugin.ErrHandshakeTimeout},
		{"no-provider", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			root := t.TempDir()
			name := "test-storage-" + tc.name
			if tc.build != nil {
				writeStdioPluginManifest(t, root, name, tc.build(t), "storage")
			}
			resolved := &config.ResolvedConfig{Config: bootStdioTestConfig(), Scope: config.ScopeProject, ProjectRoot: root}
			a, err := NewWithContext(context.Background(), filepath.Join(root, "weft.db"), root, resolved, nil, "", "", capability.New(), false, false, false)
			if a != nil {
				_ = a.Close()
				t.Fatal("unexpected App")
			}
			if err == nil {
				t.Fatal("expected startup refusal")
			}
			if tc.cause == nil {
				const want = "no storage backend available: no active plugin provides the storage component (install and enable a storage-providing plugin)"
				if err.Error() != want {
					t.Fatalf("error = %q, want %q", err, want)
				}
				return
			}
			var startup *PluginStartupError
			if !errors.As(err, &startup) {
				t.Fatalf("error = %v, want PluginStartupError", err)
			}
			if len(startup.Failures) != 1 || startup.Failures[0].Plugin != name {
				t.Fatalf("failures = %+v", startup.Failures)
			}
			if !errors.Is(err, tc.cause) {
				t.Fatalf("error = %v, want cause %v", err, tc.cause)
			}
			if !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "handshake") {
				t.Fatalf("missing diagnostic: %v", err)
			}
		})
	}
}

func TestCollectPluginStartupFailures(t *testing.T) {
	failed := func(name, transport string, state plugin.PluginState, err error) *plugin.ManagedPlugin {
		return &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: name, Transport: transport}}, State: state, Error: err}
	}
	entries := []*plugin.ManagedPlugin{
		failed("z", "stdio", plugin.StateFailed, plugin.ErrPluginEOF),
		nil, {},
		failed("active", "stdio", plugin.StateActive, plugin.ErrPluginEOF),
		failed("loaded", "stdio", plugin.StateLoaded, plugin.ErrPluginEOF),
		failed("http", "http", plugin.StateFailed, plugin.ErrPluginEOF),
		failed("nil-error", "stdio", plugin.StateFailed, nil),
		failed("a", "stdio", plugin.StateFailed, plugin.ErrHandshakeTimeout),
	}
	got := collectPluginStartupFailures(entries)
	if got == nil || len(got.Failures) != 2 || got.Failures[0].Plugin != "a" || got.Failures[1].Plugin != "z" {
		t.Fatalf("failures = %+v", got)
	}
	if !errors.Is(got, plugin.ErrPluginEOF) || !errors.Is(got, plugin.ErrHandshakeTimeout) {
		t.Fatalf("lost causes: %v", got)
	}
	if strings.Index(got.Error(), "plugin \"a\"") > strings.Index(got.Error(), "plugin \"z\"") {
		t.Fatalf("unsorted: %v", got)
	}
	entries[0].Error = nil
	if !errors.Is(got, plugin.ErrPluginEOF) {
		t.Fatal("aggregate retained mutable managed plugin")
	}
	if collectPluginStartupFailures(nil) != nil {
		t.Fatal("empty collection must be nil")
	}
}

func TestNewWithContext_FailedPluginWithHealthyStorage(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	writeStdioPluginManifest(t, root, "failed-gates", buildImmediateExitPluginBinary(t))
	resolved := &config.ResolvedConfig{Config: &config.Config{PluginsDisabled: hermeticDiskPlugins}, Scope: config.ScopeProject, ProjectRoot: root}
	a, err := NewWithContext(context.Background(), filepath.Join(root, "weft.db"), root, resolved, nil, "", "", capability.New(), false, false, false)
	if err != nil {
		t.Fatalf("healthy bundled storage must allow boot: %v", err)
	}
	defer func() { _ = a.Close() }()
	mp, ok := a.PluginManager().GetPlugin("failed-gates")
	if !ok || mp.State != plugin.StateFailed {
		t.Fatalf("fixture did not fail: %+v", mp)
	}
}

// Separate component winners must all survive Reconcile's first-error return.
func TestNewWithContext_MultiplePluginStartupFailures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	binary := buildImmediateExitPluginBinary(t)
	writeStdioPluginManifest(t, root, "z-gates", binary)
	writeStdioPluginManifest(t, root, "a-storage", binary, "storage")
	resolved := &config.ResolvedConfig{Config: bootStdioTestConfig(), Scope: config.ScopeProject, ProjectRoot: root}
	a, err := NewWithContext(context.Background(), filepath.Join(root, "weft.db"), root, resolved, nil, "", "", capability.New(), false, false, false)
	if a != nil {
		_ = a.Close()
		t.Fatal("unexpected App")
	}
	var startup *PluginStartupError
	if !errors.As(err, &startup) {
		t.Fatalf("missing aggregate: %v", err)
	}
	if len(startup.Failures) != 2 || startup.Failures[0].Plugin != "a-storage" || startup.Failures[1].Plugin != "z-gates" {
		t.Fatalf("missing sorted failures: %+v", startup.Failures)
	}
	for _, failure := range startup.Failures {
		if !errors.Is(failure.Err, plugin.ErrPluginEOF) || !strings.Contains(err.Error(), failure.Plugin) {
			t.Fatalf("lost failure: %+v in %v", failure, err)
		}
	}
}

func TestPersistentBootSelectedStorageFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	writeStdioPluginManifest(t, root, "broken-storage", buildImmediateExitPluginBinary(t), "storage")
	resolved := &config.ResolvedConfig{Config: bootStdioTestConfig(), Scope: config.ScopeProject, ProjectRoot: root}
	a, err := NewWithContext(WithCanonicalStorePolicy(context.Background(), true), filepath.Join(root, "weft.db"), root, resolved, nil, "", "", capability.New(), true, false, false)
	if a != nil {
		_ = a.Close()
		t.Fatal("broken selected storage admitted persistent boot")
	}
	var startup *PluginStartupError
	if !errors.As(err, &startup) || !errors.Is(err, plugin.ErrPluginEOF) {
		t.Fatalf("startup failure lost: %v", err)
	}
}

func TestPersistentBootUnrelatedPluginFailureWithoutStorage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	writeStdioPluginManifest(t, root, "failed-gates", buildImmediateExitPluginBinary(t))
	resolved := &config.ResolvedConfig{Config: bootStdioTestConfig(), Scope: config.ScopeProject, ProjectRoot: root}
	a, err := NewWithContext(WithCanonicalStorePolicy(context.Background(), true), filepath.Join(root, "weft.db"), root, resolved, nil, "", "", capability.New(), true, false, false)
	if err != nil {
		t.Fatalf("unrelated failure blocked storage-less persistent host: %v", err)
	}
	defer func() { _ = a.Close() }()
	mp, ok := a.PluginManager().GetPlugin("failed-gates")
	if !ok || mp.State != plugin.StateFailed {
		t.Fatalf("fixture did not fail: %+v", mp)
	}
	if a.HasStorageProvider() {
		t.Fatal("fixture unexpectedly has storage")
	}
}
