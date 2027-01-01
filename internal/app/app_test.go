package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
)

// testCapReg creates a capability.Registry with the given capabilities registered.
func testCapReg(caps ...string) *capability.Registry {
	reg := capability.New()
	for _, name := range caps {
		cat := capability.Storage
		if len(name) > 7 && name[:7] == "review:" {
			cat = capability.Review
		}
		reg.Register(capability.Capability{
			Name:     name,
			Category: cat,
			Trust:    capability.TrustCloud,
			Source:   "test",
		})
	}
	return reg
}

// hermeticDiskPlugins is the set of disk-installed plugin names tests
// disable so they do not depend on the developer's ~/.weft/plugins (or
// project-local .weft/plugins) contents. It is DISCOVERED at init time
// rather than hardcoded so the suite stays hermetic against whatever a
// developer happens to have installed without naming any specific
// out-of-tree plugin.
//
// Why disabling matters: owner resolution is authoritative through
// OwnerForComponent, so a disk-installed plugin whose manifest declares
// patterns activate_when mode="*" will WIN patterns ownership over the
// embedded weft-local plugin even in basic mode, breaking tests that
// expect weft-local to own the SDLC stack. (Previously the ActiveComps
// scan in InitRuntimeServices coincidentally fell through to weft-local
// thanks to map iteration luck — that latent flake is the silent-fallback
// bug class OwnerForComponent closes.) Disabling disk plugins at the cfg
// level is the intended way for a basic-mode test to opt out of
// disk-installed plugins it does not want.
var hermeticDiskPlugins = discoverInstalledDiskPlugins()

// discoverInstalledDiskPlugins returns the directory names of every user-
// and project-installed disk plugin on the host running the tests. It is
// best-effort: unreadable plugin directories are skipped. weft-local is
// not a disk plugin (it is materialized from the embedded bundle), so it
// is never returned here — tests that also want it off prepend "weft-local"
// explicitly.
func discoverInstalledDiskPlugins() []string {
	seen := map[string]bool{}
	var names []string
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".weft", "plugins"))
	}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs, filepath.Join(cwd, ".weft", "plugins"))
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() && !seen[e.Name()] {
				seen[e.Name()] = true
				names = append(names, e.Name())
			}
		}
	}
	return names
}

func TestNew(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := &config.ResolvedConfig{Config: &config.Config{PluginsDisabled: hermeticDiskPlugins}, Scope: config.ScopeUser}
	a, err := New(dbPath, tmpDir, cfg, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New(%q): %v", dbPath, err)
	}
	defer func() { _ = a.Close() }()

	tools := a.MCPTools()
	// ping was added as the walking-skeleton pilot for generic plugin proxying.
	// quest was originally advertised via the plugin protocol (a weft-local
	// `quest` bundle proxy); it later moved to host CORE (see below).
	// The export + import interchange tools were subsequently added (weft-local
	// advertises both as no-action top-level tools).
	// The `sync` platform tool was later removed — the dev-test sync was
	// retired in favor of the plugin-owned export/import (19 -> 18).
	// The host-builtin `quest` platform tool was later removed: the interactive
	// `quest` tool (now core-owned, won by CoreSourceRank in
	// DedupeActiveBundleToolsByOwnerRank) already shadowed it. Activity mirroring
	// now fires to the cloud fire-only sink via the capability-discovered
	// `quest_events` component (quest:activity-sink), not through a host builtin.
	// The catalog now carries only the core-owned quest (18 -> 17).
	// The observe-only `worker` platform tool (MCP `worker list`/`logs` per the
	// worker CLI+MCP design §5, no lifecycle) was then added (17 -> 18).
	// The plugin-owned doc-regions tool adds sync/verify/list as one catalog
	// entry (18 -> 19). The host-owned engines scorecard tool adds one more
	// catalog entry (19 -> 20).
	if len(tools) != 20 {
		t.Errorf("MCPTools() returned %d tools, want 20", len(tools))
	}
}

func TestNewInvalidPath(t *testing.T) {
	// The plugin subprocess owns storage startup. If the invalid database path
	// prevents the storage component from activating, App boot must fail closed
	// instead of constructing a partial runtime.
	//
	// Isolate HOME and disable any host-installed storage plugin
	// (hermeticDiskPlugins includes example-cloud) so the bundled weft-local
	// is the storage provider under test. Under the precedence-only contract an
	// installed cloud plugin would otherwise win storage (its HTTP/stdio
	// transport ignores the local DB path) and mask the failure.
	t.Setenv("HOME", t.TempDir())
	cfg := &config.ResolvedConfig{
		Config: &config.Config{PluginsDisabled: hermeticDiskPlugins},
		Scope:  config.ScopeUser,
	}
	invalidPath := "/dev/null/impossible/test.db"
	invalidDir := "/dev/null/impossible"
	if runtime.GOOS == "windows" {
		invalidPath = `C:\nul\impossible\test.db`
		invalidDir = `C:\nul\impossible`
	}
	_, err := New(invalidPath, invalidDir, cfg, nil, "", "", capability.New())
	if err == nil {
		t.Fatal("New with invalid path succeeded; want storage activation failure")
	}
	if !strings.Contains(err.Error(), "no storage backend available") {
		t.Fatalf("New with invalid path error = %v; want no-storage guard", err)
	}
}

func TestClose(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := &config.ResolvedConfig{Config: &config.Config{}, Scope: config.ScopeUser}
	a, err := New(dbPath, tmpDir, cfg, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := a.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestNewCloudMode_SkipsSQLite(t *testing.T) {
	tmpDir := t.TempDir()
	// Use a path that does not exist — cloud mode should not try to open it.
	dbPath := filepath.Join(tmpDir, "nonexistent", "test.db")

	// Cloud mode requires cloud credentials for the BFF store to serve as
	// primaryStore (since SQLite is not opened). Provide a dummy API URL
	// and key so the BFF client is created.
	cfg := &config.ResolvedConfig{Config: &config.Config{}, Scope: config.ScopeUser}
	a, err := New(dbPath, tmpDir, cfg, nil, "http://localhost:9999", "test-key", testCapReg("storage:cloud"))
	if err != nil {
		t.Fatalf("New() in cloud mode should succeed without SQLite, got: %v", err)
	}
	defer func() { _ = a.Close() }()
	if _, err := os.Stat(filepath.Dir(dbPath)); !os.IsNotExist(err) {
		t.Fatalf("cloud boot touched the local store directory: %v", err)
	}
}

// TestNewCloudMode_NoCloudPluginFallsBackToBundledStorage pins the
// precedence-only contract (the precedence-only release): deployment mode no
// longer requires a mode-specific storage plugin. With HOME isolated and no
// cloud plugin installed, boot resolves storage to the bundled weft-local by
// source precedence and succeeds — there is no longer a
// cloud-requires-an-explicit-storage-plugin guard (the former
// missingPluginComponentsError recovery path was retired with the mode concept).
//
// The remaining failure mode — NO storage provider at all — is exercised by
// TestCoreBootWithoutStorageProviderFails and TestCrossModeParity_DomainDisabled
// (every storage-capable plugin disabled → "no storage backend available").
func TestNew_NoCloudPluginFallsBackToBundledStorage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := &config.ResolvedConfig{
		Config: &config.Config{
			// Disable any user/project cloud plugins so the bundled weft-local
			// is the sole storage provider regardless of the developer/CI env.
			PluginsDisabled: hermeticDiskPlugins,
		},
		Scope: config.ScopeProject,
	}

	a, err := New(dbPath, tmpDir, cfg, nil, "https://api.example.invalid", "test-key", capability.New())
	if err != nil {
		t.Fatalf("New() with no cloud plugin should fall back to bundled storage and succeed, got: %v", err)
	}
	defer func() { _ = a.Close() }()

	if !a.componentRouter.HasStorageProvider() {
		t.Fatal("expected the bundled weft-local to provide storage by precedence when no cloud plugin is installed")
	}
}

func TestAppWithPlugins_NoPlugins(t *testing.T) {
	// App starts successfully with no plugins installed (backward compatible).
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := &config.ResolvedConfig{Config: &config.Config{}, Scope: config.ScopeUser}
	a, err := New(dbPath, tmpDir, cfg, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Close() }()

	if a.pluginManager == nil {
		t.Error("pluginManager should be non-nil even with no plugins")
	}
}

// TestEmbeddedPluginStartup verifies that weft-local is loaded via the bundled
// binary subprocess path (embedded in-process transport removed).
// Previously weft-local was registered as SourceEmbedded with an EmbeddedTransport;
// now it is loaded as SourceBundled with a RecoverableTransport (stdio subprocess).
func TestEmbeddedPluginStartup(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := &config.ResolvedConfig{Config: &config.Config{PluginsDisabled: hermeticDiskPlugins}, Scope: config.ScopeUser}
	a, err := New(dbPath, tmpDir, cfg, nil, "", "", capability.New())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Close() }()

	pm := a.PluginManager()
	if pm == nil {
		t.Fatal("PluginManager() returned nil")
	}

	// The plugin should be registered (either bundled or embedded, depending on
	// whether the bundled cache is available at test time).
	mp, ok := pm.GetPlugin("weft-local")
	if !ok {
		t.Fatal("'weft-local' not found in manager")
	}

	// It should be in active state (bundled binary started) or failed (binary missing
	// in test environment). Check it's at least loaded/attempted.
	if mp.State == "" {
		t.Error("plugin has no state")
	}

	// weft-local is loaded as SourceBundled (real subprocess binary)
	// OR SourceEmbedded (stub only, when bundled cache is empty in CI). It must
	// NOT be absent from the manager.
	validSources := map[string]bool{
		plugin.SourceBundled:  true,
		plugin.SourceEmbedded: true,
	}
	if !validSources[mp.Discovered.Source] {
		t.Errorf("plugin source = %q, want bundled or embedded", mp.Discovered.Source)
	}

	// Transport should be non-nil (RecoverableTransport for bundled, nil for embedded stub).
	if mp.Discovered.Source == plugin.SourceBundled && mp.Transport == nil {
		t.Error("bundled plugin should have non-nil transport")
	}
}

type mockResourceProvider struct {
	hasProvider bool
	queryFn     func(context.Context, json.RawMessage) (json.RawMessage, error)
}

type knowledgeSearchWireResult struct {
	Items      []knowledgeSearchWireItem `json:"items"`
	TotalCount int                       `json:"total_count"`
	Query      string                    `json:"query"`
}

type knowledgeSearchWireItem struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	Title     string  `json:"title"`
	Rationale string  `json:"rationale,omitempty"`
	Snippet   string  `json:"snippet"`
	Score     float64 `json:"score"`
	MatchedOn string  `json:"matched_on"`
}

func (m *mockResourceProvider) HasProvider() bool { return m.hasProvider }

func (m *mockResourceProvider) Query(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	return m.queryFn(ctx, params)
}

func (m *mockResourceProvider) Get(context.Context, string) (json.RawMessage, error) {
	return nil, errors.New("unexpected get call")
}

func TestKnowledgeSearchFromResourceProvider(t *testing.T) {
	rp := &mockResourceProvider{
		hasProvider: true,
		queryFn: func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
			var req struct {
				Action  string `json:"action"`
				Query   string `json:"query"`
				Subject string `json:"subject"`
				Limit   int    `json:"limit"`
			}
			if err := json.Unmarshal(params, &req); err != nil {
				t.Fatalf("unmarshal request: %v", err)
			}
			if req.Action != "search" {
				t.Fatalf("action = %q, want search", req.Action)
			}
			if req.Query != "architecture cache backend" {
				t.Fatalf("query = %q", req.Query)
			}
			// The adapter forwards the scope opaquely under the neutral
			// "subject" key and composes no domain-specific key.
			if req.Subject != "proj-1" {
				t.Fatalf("subject = %q, want proj-1", req.Subject)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(params, &raw); err != nil {
				t.Fatalf("unmarshal raw: %v", err)
			}
			if _, ok := raw["project_id"]; ok {
				t.Fatalf("adapter must not compose a project_id key; params=%s", params)
			}
			if req.Limit != 3 {
				t.Fatalf("limit = %d", req.Limit)
			}

			return json.Marshal(knowledgeSearchWireResult{
				Query:      req.Query,
				TotalCount: 1,
				Items: []knowledgeSearchWireItem{{
					ID:      "dec-1",
					Title:   "Use Redis for session storage",
					Snippet: "Prior human decision approved Redis.",
				}},
			})
		},
	}

	search := pluginruntime.KnowledgeSearchFromResourceProvider(rp)
	result, err := search(context.Background(), "architecture cache backend", "proj-1", 3)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	if result.TotalCount != 1 {
		t.Fatalf("total_count = %d, want 1", result.TotalCount)
	}
	if len(result.Items) != 1 || result.Items[0].ID != "dec-1" {
		t.Fatalf("items = %+v", result.Items)
	}
}

func TestKnowledgeSearchFromResourceProvider_DecodeError(t *testing.T) {
	rp := &mockResourceProvider{
		hasProvider: true,
		queryFn: func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{`), nil
		},
	}

	search := pluginruntime.KnowledgeSearchFromResourceProvider(rp)
	_, err := search(context.Background(), "q", "proj-1", 1)
	if err == nil {
		t.Fatal("expected decode error")
	}
}

func TestKnowledgeSearchFromResourceProvider_WithInactiveResourceProvider(t *testing.T) {
	rp := &mockResourceProvider{hasProvider: false}

	search := pluginruntime.KnowledgeSearchFromResourceProvider(rp)
	if search != nil {
		t.Fatal("expected nil knowledge search function")
	}
}
