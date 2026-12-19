package plugin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/config"
)

// mockTransport is a simple Transport for testing.
type mockTransport struct {
	closed bool
}

func (m *mockTransport) Send(_ context.Context, _ *Request) (*Response, error) {
	return &Response{Type: TypeResponse}, nil
}

func (m *mockTransport) Listen(_ context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}

func (m *mockTransport) Close() error {
	m.closed = true
	return nil
}

func TestPluginManager_LoadHTTPPlugin(t *testing.T) {
	t.Setenv("TEST_API_URL", "https://api.example.com")

	pm := NewPluginManager()
	err := pm.Load([]DiscoveredPlugin{
		{
			Manifest: &Manifest{
				Name:      "http-plugin",
				Version:   "1.0.0",
				Transport: "http",
				Endpoint:  "${TEST_API_URL}",
				Components: NewComponentMap(map[string]*Component{
					"gates": &Component{Enabled: true},
				}),
			},
			Dir:    "/tmp",
			Source: "project",
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	mp, ok := pm.GetPlugin("http-plugin")
	if !ok {
		t.Fatal("plugin not loaded")
	}
	if mp.State != StateLoaded {
		t.Errorf("state = %q, want %q", mp.State, StateLoaded)
	}
}

func TestPluginManager_LoadStdioPluginUsesRecoverableTransport(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "plugin.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	pm := NewPluginManager()
	err := pm.Load([]DiscoveredPlugin{
		{
			Manifest: &Manifest{
				Name:      "stdio-plugin",
				Version:   "1.0.0",
				Transport: "stdio",
				Binary:    script,
				Components: NewComponentMap(map[string]*Component{
					"gates": &Component{Enabled: true},
				}),
			},
			Dir:    dir,
			Source: SourceProject,
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	mp, ok := pm.GetPlugin("stdio-plugin")
	if !ok {
		t.Fatal("plugin not loaded")
	}
	if _, ok := mp.Transport.(*RecoverableTransport); !ok {
		t.Fatalf("transport type = %T, want *RecoverableTransport", mp.Transport)
	}
}

func TestPluginManager_UnmetDependency(t *testing.T) {
	pm := NewPluginManager()
	err := pm.Load([]DiscoveredPlugin{
		{
			Manifest: &Manifest{
				Name:      "dep-plugin",
				Version:   "1.0.0",
				Transport: "http",
				Endpoint:  "https://api.example.com",
				Dependencies: []Dependency{
					{Name: "missing-plugin", Version: ">=1.0.0"},
				},
				Components: NewComponentMap(map[string]*Component{
					"gates": &Component{Enabled: true},
				}),
			},
			Dir:    "/tmp",
			Source: "project",
		},
	})
	if err == nil {
		t.Fatal("expected error for unmet dependency")
	}
	if !strings.Contains(err.Error(), "missing-plugin") {
		t.Errorf("error should mention missing plugin, got: %v", err)
	}
}

func TestPluginManager_ActivateDeactivate(t *testing.T) {
	pm := NewPluginManager()
	// Manually insert a plugin with a mock transport.
	mp := &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{Name: "test-plugin"},
		},
		Transport:   &mockTransport{},
		State:       StateLoaded,
		ActiveComps: make(map[string]bool),
	}
	pm.plugins["test-plugin"] = mp

	if err := pm.Activate("test-plugin", []string{"gates", "storage"}); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if mp.State != StateActive {
		t.Errorf("state = %q, want %q", mp.State, StateActive)
	}
	if !mp.ActiveComps["gates"] {
		t.Error("expected gates to be active")
	}
	if !mp.ActiveComps["storage"] {
		t.Error("expected storage to be active")
	}

	if err := pm.Deactivate("test-plugin"); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}
	if mp.State != StateInactive {
		t.Errorf("state = %q, want %q", mp.State, StateInactive)
	}
	if mp.Transport.(*mockTransport).closed != true {
		t.Error("expected transport to be closed")
	}
}

func TestPluginManager_Close(t *testing.T) {
	pm := NewPluginManager()
	mt := &mockTransport{}
	pm.plugins["p1"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "p1"}},
		Transport:   mt,
		State:       StateActive,
		ActiveComps: map[string]bool{"gates": true},
	}

	if err := pm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !mt.closed {
		t.Error("expected transport to be closed")
	}
}

func TestPluginManager_FailedPlugin(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["bad"] = &ManagedPlugin{
		State: StateFailed,
		Error: fmt.Errorf("handshake failed"),
	}

	err := pm.Activate("bad", []string{"gates"})
	if err == nil {
		t.Fatal("expected error for failed plugin")
	}
}

func TestPluginManager_ActivePlugins(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["a"] = &ManagedPlugin{State: StateActive}
	pm.plugins["b"] = &ManagedPlugin{State: StateLoaded}
	pm.plugins["c"] = &ManagedPlugin{State: StateActive}

	active := pm.ActivePlugins()
	if len(active) != 2 {
		t.Errorf("expected 2 active plugins, got %d", len(active))
	}
}

func TestLoadEmbeddedWithTransport(t *testing.T) {
	transport := NewEmbeddedTransport()
	pm := NewPluginManager()

	m := &Manifest{
		Name:      "test-embedded",
		Version:   "1.0.0",
		Transport: "stdio",
		Binary:    "test",
		Components: NewComponentMap(map[string]*Component{
			"patterns": &Component{Enabled: true},
			"gates":    &Component{Enabled: true},
		}),
	}

	pm.LoadEmbeddedWithTransport(m, transport)

	mp, ok := pm.GetPlugin("test-embedded")
	if !ok {
		t.Fatal("plugin not found after LoadEmbeddedWithTransport")
	}
	if mp.State != StateActive {
		t.Errorf("state = %q, want %q", mp.State, StateActive)
	}
	if mp.Transport == nil {
		t.Error("expected non-nil transport")
	}
	if !mp.ActiveComps["patterns"] {
		t.Error("patterns component not active")
	}
	if !mp.ActiveComps["gates"] {
		t.Error("gates component not active")
	}
	if mp.Discovered.Source != SourceEmbedded {
		t.Errorf("source = %q, want %q", mp.Discovered.Source, SourceEmbedded)
	}
}

func TestLoadEmbeddedWithTransport_DiskOverrides(t *testing.T) {
	pm := NewPluginManager()

	// Load a disk plugin first.
	err := pm.Load([]DiscoveredPlugin{{
		Manifest: &Manifest{
			Name:      "test-plugin",
			Version:   "1.0.0",
			Transport: "stdio",
			Binary:    "nonexistent-but-ok-for-test",
			Components: NewComponentMap(map[string]*Component{
				"patterns": &Component{Enabled: true},
			}),
		},
		Dir:    "/tmp",
		Source: SourceProject,
	}})
	// Binary resolution will fail, but plugin is still loaded (in failed state).
	_ = err

	// Try to load embedded with transport — should be skipped.
	transport := NewEmbeddedTransport()
	pm.LoadEmbeddedWithTransport(&Manifest{
		Name:      "test-plugin",
		Version:   "0.1.0",
		Transport: "stdio",
		Binary:    "test",
		Components: NewComponentMap(map[string]*Component{
			"patterns": &Component{Enabled: true},
		}),
	}, transport)

	mp, ok := pm.GetPlugin("test-plugin")
	if !ok {
		t.Fatal("plugin not found")
	}
	// Should still be the disk version, not embedded.
	if mp.Discovered.Source == SourceEmbedded {
		t.Error("expected disk plugin to take precedence over embedded")
	}
}

func TestPluginManager_LoadEmbedded(t *testing.T) {
	pm := NewPluginManager()

	m := &Manifest{
		Name:      "test-embedded",
		Version:   "1.0.0",
		Transport: "stdio",
		Binary:    "test",
		Components: NewComponentMap(map[string]*Component{
			"gates":    &Component{Enabled: true},
			"patterns": &Component{Enabled: true},
		}),
	}

	pm.LoadEmbedded(m)

	mp, ok := pm.GetPlugin("test-embedded")
	if !ok {
		t.Fatal("embedded plugin not found after LoadEmbedded")
	}
	if mp.State != StateActive {
		t.Errorf("state = %q, want %q", mp.State, StateActive)
	}
	if mp.Transport != nil {
		t.Error("embedded plugin transport should be nil")
	}
	if mp.Discovered.Source != SourceEmbedded {
		t.Errorf("source = %q, want %q", mp.Discovered.Source, SourceEmbedded)
	}
	if mp.Discovered.Dir != "" {
		t.Errorf("dir = %q, want empty", mp.Discovered.Dir)
	}
	if !mp.ActiveComps["gates"] {
		t.Error("expected 'gates' component to be active")
	}
	if !mp.ActiveComps["patterns"] {
		t.Error("expected 'patterns' component to be active")
	}
}

func TestPluginManager_LoadEmbedded_DiskOverridesEmbedded(t *testing.T) {
	pm := NewPluginManager()

	// Load embedded first.
	embedded := &Manifest{
		Name:      "my-plugin",
		Version:   "0.1.0",
		Transport: "stdio",
		Binary:    "test",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	pm.LoadEmbedded(embedded)

	// Load disk plugin with the same name — should override.
	diskManifest := &Manifest{
		Name:      "my-plugin",
		Version:   "2.0.0",
		Transport: "http",
		Endpoint:  "https://example.com",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	err := pm.Load([]DiscoveredPlugin{
		{
			Manifest: diskManifest,
			Dir:      "/tmp/my-plugin",
			Source:   SourceProject,
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	mp, ok := pm.GetPlugin("my-plugin")
	if !ok {
		t.Fatal("plugin not found")
	}
	// Disk plugin should have overwritten the embedded one.
	if mp.Discovered.Source != SourceProject {
		t.Errorf("source = %q, want %q (disk should override embedded)", mp.Discovered.Source, SourceProject)
	}
	if mp.Discovered.Manifest.Version != "2.0.0" {
		t.Errorf("version = %q, want %q", mp.Discovered.Manifest.Version, "2.0.0")
	}
}

func TestPluginManager_LoadEmbedded_SkipsIfAlreadyLoaded(t *testing.T) {
	pm := NewPluginManager()

	// Pre-load a disk plugin.
	pm.plugins["my-plugin"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{Name: "my-plugin", Version: "2.0.0"},
			Source:   SourceProject,
		},
		State:       StateLoaded,
		ActiveComps: make(map[string]bool),
	}

	// Attempt to load embedded with the same name — should be skipped.
	embedded := &Manifest{
		Name:      "my-plugin",
		Version:   "0.1.0",
		Transport: "stdio",
		Binary:    "test",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	pm.LoadEmbedded(embedded)

	mp, _ := pm.GetPlugin("my-plugin")
	if mp.Discovered.Manifest.Version != "2.0.0" {
		t.Errorf("version = %q, want %q (existing should not be overwritten)", mp.Discovered.Manifest.Version, "2.0.0")
	}
}

func TestPluginManager_AllPlugins(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["a"] = &ManagedPlugin{State: StateActive}
	pm.plugins["b"] = &ManagedPlugin{State: StateLoaded}
	pm.plugins["c"] = &ManagedPlugin{State: StateFailed}

	all := pm.AllPlugins()
	if len(all) != 3 {
		t.Errorf("expected 3 plugins, got %d", len(all))
	}
}

// TestComponentActivation verifies that PluginManager.ActivateFromConfig reads
// config PluginConfig settings and sets ActiveComps correctly, and that
// ComponentRouter only dispatches to plugins whose components are active.
func TestComponentActivation(t *testing.T) {
	pm := NewPluginManager()

	// Register two plugins manually.
	pm.plugins["cloud-plugin"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: "cloud-plugin",
				Components: NewComponentMap(map[string]*Component{
					"gates":     &Component{Enabled: true},
					"resources": &Component{Enabled: true},
				}),
			},
			Source: "user",
		},
		Transport:   &mockTransport{},
		State:       StateLoaded,
		ActiveComps: make(map[string]bool),
	}
	pm.plugins["local-plugin"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: "local-plugin",
				Components: NewComponentMap(map[string]*Component{
					"storage": &Component{Enabled: true},
				}),
			},
			Source: "user",
		},
		Transport:   &mockTransport{},
		State:       StateLoaded,
		ActiveComps: make(map[string]bool),
	}

	// Activate from config: cloud-plugin gets gates+resources, local-plugin gets storage only.
	cfg := map[string]config.PluginConfig{
		"cloud-plugin": {"gates": true, "resources": true, "storage": false, "patterns": false},
		"local-plugin": {"gates": false, "resources": false, "storage": true, "patterns": false},
	}
	pm.ActivateFromConfig(cfg)

	// Verify cloud-plugin ActiveComps.
	cp, _ := pm.GetPlugin("cloud-plugin")
	if cp.State != StateActive {
		t.Errorf("cloud-plugin state = %q, want %q", cp.State, StateActive)
	}
	if !cp.ActiveComps["gates"] {
		t.Error("cloud-plugin: expected gates active")
	}
	if !cp.ActiveComps["resources"] {
		t.Error("cloud-plugin: expected resources active")
	}
	if cp.ActiveComps["storage"] {
		t.Error("cloud-plugin: expected storage inactive")
	}

	// Verify local-plugin ActiveComps.
	lp, _ := pm.GetPlugin("local-plugin")
	if lp.State != StateActive {
		t.Errorf("local-plugin state = %q, want %q", lp.State, StateActive)
	}
	if lp.ActiveComps["gates"] {
		t.Error("local-plugin: expected gates inactive")
	}
	if !lp.ActiveComps["storage"] {
		t.Error("local-plugin: expected storage active")
	}

	// Verify ComponentRouter only routes to the plugin with the active component.
	router := NewComponentRouter(pm)

	// Gates should go to cloud-plugin (only one with gates active).
	gateProvider := router.findProvider("gates")
	if gateProvider == nil {
		t.Fatal("expected a gate provider")
	}
	if gateProvider.Discovered.Manifest.Name != "cloud-plugin" {
		t.Errorf("gates routed to %q, want %q", gateProvider.Discovered.Manifest.Name, "cloud-plugin")
	}

	// Storage should go to local-plugin (only one with storage active).
	storageProvider := router.findProvider("storage")
	if storageProvider == nil {
		t.Fatal("expected a storage provider")
	}
	if storageProvider.Discovered.Manifest.Name != "local-plugin" {
		t.Errorf("storage routed to %q, want %q", storageProvider.Discovered.Manifest.Name, "local-plugin")
	}
}

// TestComponentActivation_ValidateUninstalledPlugins verifies that
// ValidatePluginConfigs warns about config entries for uninstalled plugins.
func TestComponentActivation_ValidateUninstalledPlugins(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["installed-plugin"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{Manifest: &Manifest{Name: "installed-plugin"}},
		State:      StateLoaded,
	}

	cfg := map[string]config.PluginConfig{
		"installed-plugin":   {"gates": true},
		"uninstalled-plugin": {"storage": true},
	}
	warnings := pm.ValidatePluginConfigs(cfg)
	if len(warnings) != 1 {
		t.Fatalf("expected 1 warning, got %d: %v", len(warnings), warnings)
	}
	if !strings.Contains(warnings[0], "uninstalled-plugin") {
		t.Errorf("warning should mention uninstalled-plugin, got: %s", warnings[0])
	}
}

// TestPluginSourceRank_Exported asserts the exported PluginSourceRank
// helper applies the same precedence as the package-internal pluginSourceRank
// used by preferredPluginForComponent AND by the bundled process provider
// (NewBundledProcessProviderExcluding). internal/app dedup logic depends on
// these values agreeing exactly (project=4, user=installed=3, embedded=2,
// bundled=1, unknown=0); a drift here would silently let an MCP catalog publish the
// wrong owner for a duplicate tool name. An earlier refactor
// collapsed processSourcePriority into this ranker, so the single source
// of truth lives here and pluginSourceRank covers both callers.
func TestPluginSourceRank_Exported(t *testing.T) {
	cases := []struct {
		name   string
		source string
		want   int
	}{
		{"project wins", SourceProject, 4},
		{"user installed tier", SourceUser, 3},
		{"installed shares user tier", SourceInstalled, 3},
		{"embedded above bundled", SourceEmbedded, 2},
		{"bundled last among known", SourceBundled, 1},
		{"unknown falls back to zero", "garbage", 0},
		{"empty string falls back to zero", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PluginSourceRank(tc.source)
			if got != tc.want {
				t.Errorf("PluginSourceRank(%q) = %d, want %d", tc.source, got, tc.want)
			}
			// Symmetry with the package-internal ranker.
			if got != pluginSourceRank(tc.source) {
				t.Errorf("PluginSourceRank(%q)=%d diverges from pluginSourceRank=%d", tc.source, got, pluginSourceRank(tc.source))
			}
		})
	}
}

func TestPluginSourceRank_BundledLowestRealSource(t *testing.T) {
	if PluginSourceRank(SourceProject) <= PluginSourceRank(SourceUser) {
		t.Fatalf("project rank must exceed user rank")
	}
	if PluginSourceRank(SourceUser) != PluginSourceRank(SourceInstalled) {
		t.Fatalf("user rank must equal installed rank")
	}
	if PluginSourceRank(SourceInstalled) <= PluginSourceRank(SourceEmbedded) {
		t.Fatalf("installed rank must exceed embedded rank")
	}
	if PluginSourceRank(SourceEmbedded) <= PluginSourceRank(SourceBundled) {
		t.Fatalf("embedded rank must exceed bundled rank")
	}
	if PluginSourceRank(SourceBundled) <= PluginSourceRank("nonsense-source") {
		t.Fatalf("bundled rank must exceed unknown rank")
	}
	if got := PluginSourceRank(SourceBundled); got != 1 {
		t.Fatalf("PluginSourceRank(SourceBundled) = %d, want 1", got)
	}
}

func startLoginProbe(t *testing.T, dp DiscoveredPlugin) *PluginManager {
	t.Helper()
	pm := NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	if err := pm.Load([]DiscoveredPlugin{dp}); err != nil {
		t.Fatal(err)
	}
	if err := pm.Activate("login-probe", []string{"gates"}); err != nil {
		t.Fatal(err)
	}
	return pm
}

func TestLoadSubset_LoginName(t *testing.T) {
	for _, mode := range []string{"enforce", "observe"} {
		for _, tc := range []struct {
			name        string
			consume     bool
			user, login string
		}{
			{"scheduler", true, "first", "second"},
			{"attached", true, "first", "second"},
			{"blocked", true, "absent", "second"},
			{"undeclared", false, "absent", "absent"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Setenv(envModeVar, mode)
				t.Setenv("USER", "first")
				t.Setenv("LOGNAME", "second")
				root := t.TempDir()
				dp := DiscoveredPlugin{Dir: loginProbe(t), Source: SourceProject, Manifest: loginManifest(t, ""), Env: map[string]string{"WEFT_PROJECT_ROOT": root}}
				dp.Manifest.ConsumesLoginName = tc.consume
				var err error
				plugins := []DiscoveredPlugin{dp}
				if tc.name == "attached" {
					plugins, err = AttachPluginEnvironment(plugins, "", root, coreplugin.ConfigSnapshot{})
				} else {
					if tc.name == "scheduler" {
						dp.Env["WEFT_PLUGIN_CONFIG"] = "{}"
					}
					plugins, err = AttachWorkspaceEnvironment(plugins, root)
				}
				if err != nil {
					t.Fatal(err)
				}
				dp = plugins[0]
				switch tc.name {
				case "blocked":
					dp.BlockedEnv = []string{"USER"}
				case "undeclared", "attached":
					if mode == "observe" && !tc.consume {
						tc.user, tc.login = "override", "second"
						dp.Env["USER"] = "override"
						break
					}
					dp.Env["USER"] = "override"
					dp.Env["Logname"] = "override"
					dp.Env["User"] = "override"
				}
				startLoginProbe(t, dp)
				observeLogin(t, dp.Dir, tc.user, tc.login)
			})
		}
	}
}

func TestLoadSubset_WorkerEnforceLoginNameOnlyWhenDeclared(t *testing.T) {
	t.Setenv(envModeVar, "enforce")
	t.Setenv("USER", "first")
	t.Setenv("LOGNAME", "second")
	for _, declared := range []bool{false, true} {
		root := t.TempDir()
		dp := DiscoveredPlugin{Dir: loginProbe(t), Source: SourceProject, Manifest: loginManifest(t, ""), Env: map[string]string{"WEFT_PROJECT_ROOT": root}}
		dp.Manifest.ConsumesLoginName = declared
		plugins, err := AttachWorkspaceEnvironment([]DiscoveredPlugin{dp}, root)
		if err != nil {
			t.Fatal(err)
		}
		AttachLeaseRootEnvironment(plugins)
		AttachAdhocReferenceEnvironment(plugins)
		startLoginProbe(t, plugins[0])
		if declared {
			observeLogin(t, dp.Dir, "first", "second")
		} else {
			observeLogin(t, dp.Dir, "absent", "absent")
		}
	}
}

func TestLoadSubset_ObserveUndeclaredAmbientLoginName(t *testing.T) {
	t.Setenv(envModeVar, "observe")
	t.Setenv("USER", "first")
	t.Setenv("LOGNAME", "second")
	dp := DiscoveredPlugin{Dir: loginProbe(t), Source: SourceProject, Manifest: loginManifest(t, "")}
	plugins, err := AttachPluginEnvironment([]DiscoveredPlugin{dp}, "", t.TempDir(), coreplugin.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	pm := startLoginProbe(t, plugins[0])
	observeLogin(t, dp.Dir, "first", "second")
	t.Setenv("USER", "changed")
	if _, err := pm.ReloadPlugin("login-probe"); err != nil {
		t.Fatal(err)
	}
	observeLogin(t, dp.Dir, "changed", "second")
}
