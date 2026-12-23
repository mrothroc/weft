package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/auth"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

func captureAppLogs(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

func requireNamesInText(t *testing.T, what, text string, names ...string) {
	t.Helper()
	for _, name := range names {
		if !strings.Contains(text, name) {
			t.Fatalf("%s does not name %q: %s", what, name, text)
		}
	}
}

// latchedCapabilityConflict builds a manager whose manifest snapshot has
// latched a publication refusal naming cap:conflict and both plugins.
func latchedCapabilityConflict(t *testing.T) (*plugin.PluginManager, coreplugin.ConfigSnapshot) {
	t.Helper()
	pm := plugin.NewPluginManager()
	for _, fixture := range []struct {
		plugin, component string
		composable        *bool
	}{
		{"plugin-alpha", "alpha", boolPtr(true)},
		{"plugin-beta", "beta", boolPtr(true)},
	} {
		manifest := &plugin.Manifest{
			Name: fixture.plugin,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				fixture.component: {Enabled: true, Capabilities: []plugin.CapabilityDecl{{
					Name: "cap:conflict", Trust: "local", Composable: *fixture.composable,
				}}},
			}),
		}
		pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceUser}, nil)
	}
	cfg := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(cfg); err != nil {
		t.Fatalf("initial composable agreement: %v", err)
	}
	beta, ok := pm.GetPlugin("plugin-beta")
	if !ok {
		t.Fatal("plugin-beta missing")
	}
	beta.Discovered.Manifest.Components.Get("beta").Capabilities[0].Composable = false
	if _, err := pm.Reconcile(cfg); err == nil {
		t.Fatal("reconcile accepted mixed composable declarations")
	}
	return pm, cfg
}

func boolPtr(v bool) *bool { return &v }

func snapshotReadyPlugin(t *testing.T, pluginName, capName string) *plugin.PluginManager {
	t.Helper()
	pm := plugin.NewPluginManager()
	manifest := &plugin.Manifest{
		Name: pluginName,
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"tools": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{
				Name: capName, Trust: "local",
			}}},
		}),
	}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceUser}, nil)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("reconcile %s: %v", pluginName, err)
	}
	return pm
}

// Site internal/app/plugin_activation.go: snapshot-refusal branch.
func TestRegisterManifestCapabilitiesSnapshotRefusalLogsAndReturnsNames(t *testing.T) {
	pm, _ := latchedCapabilityConflict(t)
	reg := capability.New()
	logs := captureAppLogs(t, slog.LevelWarn)

	err := registerManifestCapabilitiesByOwnership(pm, reg)
	if err == nil {
		t.Fatal("snapshot refusal returned nil")
	}
	requireNamesInText(t, "returned snapshot refusal", err.Error(), "cap:conflict", "plugin-alpha", "plugin-beta")
	requireNamesInText(t, "logged snapshot refusal", logs.String(), "capability snapshot refused", "cap:conflict", "plugin-alpha", "plugin-beta")
}

// Site internal/app/plugin_activation.go: ReplaceNamespace-refusal branch.
func TestRegisterManifestCapabilitiesBatchRefusalLogsAndReturnsNames(t *testing.T) {
	pm := snapshotReadyPlugin(t, "plugin-snapshot", "cap:batch-conflict")
	reg := capability.New()
	if err := reg.ReplaceNamespace("other", []capability.Capability{{
		Name: "cap:batch-conflict", Source: "other-plugin", Component: "other-component", Composable: true,
	}}); err != nil {
		t.Fatalf("seed conflicting namespace: %v", err)
	}
	logs := captureAppLogs(t, slog.LevelWarn)

	err := registerManifestCapabilitiesByOwnership(pm, reg)
	if err == nil {
		t.Fatal("batch registration refusal returned nil")
	}
	requireNamesInText(t, "returned batch refusal", err.Error(), "cap:batch-conflict", "plugin-snapshot", "other-plugin")
	requireNamesInText(t, "logged batch refusal", logs.String(), "capability snapshot refused", "cap:batch-conflict", "plugin-snapshot", "other-plugin")
}

// Site internal/app/app.go login callback wiring.
func TestCapabilityRegistrationOnLoginLogsAndReturnsError(t *testing.T) {
	pm, _ := latchedCapabilityConflict(t)
	reg := capability.New()
	logs := captureAppLogs(t, slog.LevelWarn)
	refreshes := 0

	err := registerManifestCapabilitiesOnLogin(pm, reg, func() { refreshes++ })
	if err == nil {
		t.Fatal("login callback discarded capability registration error")
	}
	if refreshes != 1 {
		t.Fatalf("login refresh calls = %d, want 1", refreshes)
	}
	requireNamesInText(t, "returned login error", err.Error(), "cap:conflict", "plugin-alpha", "plugin-beta")
	requireNamesInText(t, "logged login refusal", logs.String(), "after login", "cap:conflict", "plugin-alpha", "plugin-beta")
}

// Site internal/app/app.go ownership-change callback wiring.
func TestCapabilityRegistrationOnOwnershipChangeLogsNames(t *testing.T) {
	pm, _ := latchedCapabilityConflict(t)
	reg := capability.New()
	logs := captureAppLogs(t, slog.LevelWarn)
	refreshes := 0

	registerManifestCapabilitiesOnOwnershipChange(pm, reg, func() { refreshes++ })
	if refreshes != 1 {
		t.Fatalf("ownership-change refresh calls = %d, want 1", refreshes)
	}
	requireNamesInText(t, "logged ownership-change refusal", logs.String(), "after ownership change", "cap:conflict", "plugin-alpha", "plugin-beta")
}

// latchActiveAppCapabilityConflict mutates two active bundled plugin
// components to declare the same capability with incompatible composability, so
// the next Reconcile latches an ErrCapabilityConflict naming the plugin and
// capability. It returns those two names.
func latchActiveAppCapabilityConflict(t *testing.T, pm *plugin.PluginManager) (string, string) {
	t.Helper()
	const capName = "cap:latch-conflict"
	mp, ok := pm.GetPlugin("weft-local")
	if !ok || mp.Discovered.Manifest == nil {
		t.Fatal("weft-local plugin unavailable")
	}
	var decls []*plugin.Component
	for component, active := range mp.ActiveComps {
		if !active {
			continue
		}
		decl := mp.Discovered.Manifest.Components.Get(component)
		if decl != nil {
			decls = append(decls, decl)
		}
	}
	if len(decls) < 2 {
		t.Fatalf("weft-local active manifest components = %d, need 2", len(decls))
	}
	decls[0].Capabilities = append(decls[0].Capabilities, plugin.CapabilityDecl{
		Name: capName, Trust: "local", Composable: false,
	})
	decls[1].Capabilities = append(decls[1].Capabilities, plugin.CapabilityDecl{
		Name: capName, Trust: "local", Composable: true,
	})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err == nil {
		t.Fatal("reconcile accepted mixed composable capability declarations")
	}
	return "weft-local", capName
}

func capabilityUnavailableApp(t *testing.T, authClient auth.Client) *App {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	tmpDir := t.TempDir()
	resolved := &config.ResolvedConfig{
		Config:      &config.Config{PluginsDisabled: hermeticDiskPlugins},
		Scope:       config.ScopeUser,
		ProjectRoot: tmpDir,
	}
	a, err := New(tmpDir+"/test.db", tmpDir, resolved, authClient, "", "", capability.New())
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// Exercise the callback registered at internal/app/app.go's ownership-change
// site through App.New and PluginManager.Reconcile.
func TestAppOwnershipChangeCapabilityRefusalLogsNames(t *testing.T) {
	a := capabilityUnavailableApp(t, nil)
	logs := captureAppLogs(t, slog.LevelWarn)
	pluginName, capName := latchActiveAppCapabilityConflict(t, a.pluginManager)
	requireNamesInText(t, "ownership-change refusal log", logs.String(), "after ownership change", pluginName, capName)
}

// Exercise the callback registered at internal/app/app.go's login site through
// App.New and AuthTool.Handle, proving the refusal reaches the login result and
// the log names both plugin and capability.
func TestAppLoginCapabilityRefusalIsReturnedAndLogged(t *testing.T) {
	const pluginName = "weft-local"
	a := capabilityUnavailableApp(t, &capabilityLoginAuthClient{})
	gotPlugin, capName := latchActiveAppCapabilityConflict(t, a.pluginManager)
	if gotPlugin != pluginName {
		t.Fatalf("conflicting plugin = %q, want %q", gotPlugin, pluginName)
	}
	logs := captureAppLogs(t, slog.LevelWarn)
	// Clear logs produced during conflict latch before invoking login.
	logs.Reset()

	req := gomcp.CallToolRequest{}
	req.Params.Name = "auth"
	req.Params.Arguments = map[string]any{"action": "login", "token": "test-token"}
	result, err := a.authTool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("auth login: %v", err)
	}
	if result == nil || len(result.Content) == 0 {
		t.Fatal("auth login returned no content")
	}
	text, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("auth login content type = %T", result.Content[0])
	}
	requireNamesInText(t, "login result", text.Text, "MCP tool refresh failed", pluginName, capName)
	requireNamesInText(t, "login refusal log", logs.String(), "after login", pluginName, capName)
}

type capabilityLoginAuthClient struct{}

func (capabilityLoginAuthClient) GetValidToken(context.Context) (string, error) {
	return "", auth.ErrUnauthenticated
}
func (capabilityLoginAuthClient) GetSession(context.Context) (*auth.Session, error) {
	return nil, auth.ErrUnauthenticated
}
func (capabilityLoginAuthClient) IsAuthenticated() bool        { return false }
func (capabilityLoginAuthClient) HasSession() bool             { return false }
func (capabilityLoginAuthClient) HasAnySession() bool          { return false }
func (capabilityLoginAuthClient) HasBrowserAuth() bool         { return false }
func (capabilityLoginAuthClient) Logout(context.Context) error { return nil }
func (capabilityLoginAuthClient) Login(context.Context, io.Writer) (*auth.Session, error) {
	return nil, auth.ErrUnauthenticated
}
func (capabilityLoginAuthClient) LoginWithToken(context.Context, string, ...string) (*auth.Session, error) {
	return &auth.Session{IDToken: "test-token", Email: "operator@example.com"}, nil
}
