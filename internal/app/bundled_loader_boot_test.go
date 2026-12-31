package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
)

type bundledBootLogRecord struct {
	attrs map[string]any
}

type bundledBootLogHandler struct {
	mu     sync.Mutex
	events map[string][]bundledBootLogRecord
}

func newBundledBootLogHandler() *bundledBootLogHandler {
	return &bundledBootLogHandler{
		events: make(map[string][]bundledBootLogRecord),
	}
}

func (h *bundledBootLogHandler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h *bundledBootLogHandler) Handle(_ context.Context, record slog.Record) error {
	attrs := make(map[string]any)
	record.Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = bundledBootSlogValue(attr.Value)
		return true
	})

	event, _ := attrs["event"].(string)
	if event == "" {
		return nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.events[event] = append(h.events[event], bundledBootLogRecord{attrs: attrs})
	return nil
}

func (h *bundledBootLogHandler) WithAttrs([]slog.Attr) slog.Handler {
	return h
}

func (h *bundledBootLogHandler) WithGroup(string) slog.Handler {
	return h
}

func (h *bundledBootLogHandler) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = make(map[string][]bundledBootLogRecord)
}

func (h *bundledBootLogHandler) eventCount(event string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.events[event])
}

func bundledBootSlogValue(value slog.Value) any {
	value = value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		return value.String()
	case slog.KindInt64:
		return value.Int64()
	case slog.KindUint64:
		return value.Uint64()
	case slog.KindBool:
		return value.Bool()
	case slog.KindDuration:
		return value.Duration()
	case slog.KindFloat64:
		return value.Float64()
	default:
		return value.Any()
	}
}

func installBundledBootLogger(t *testing.T) *bundledBootLogHandler {
	t.Helper()

	handler := newBundledBootLogHandler()
	previous := slog.Default()
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() {
		slog.SetDefault(previous)
	})
	return handler
}

func bundledBootManifestName(t *testing.T) string {
	t.Helper()

	entries, err := bundled.FS.ReadDir("staged")
	if err != nil {
		t.Fatalf("ReadDir(staged): %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := bundled.FS.ReadFile(path.Join("staged", entry.Name(), "plugin.yaml"))
		if err != nil {
			t.Fatalf("ReadFile bundled plugin.yaml for %s: %v", entry.Name(), err)
		}
		manifest, err := plugin.ParseManifest(data)
		if err != nil {
			t.Fatalf("ParseManifest bundled plugin %s: %v", entry.Name(), err)
		}
		if manifest != nil && manifest.Name != "" {
			return manifest.Name
		}
	}
	t.Fatal("no bundled plugin manifest found")
	return ""
}

func setBundledBootEnv(t *testing.T, cacheRoot string) {
	t.Helper()

	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", cacheRoot)
}

func initBundledBootPlugins(t *testing.T, projectRoot string) pluginResult {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "weft.db")
	pr := initPlugins(t.Context(), dbPath, projectRoot, &config.Config{}, "", capability.New(), nil)
	t.Cleanup(func() {
		_ = pr.pluginMgr.Close()
	})
	return pr
}

func assertBundledBootCacheEvents(t *testing.T, handler *bundledBootLogHandler, wantMiss, wantHit int) {
	t.Helper()

	if got := handler.eventCount("cache-miss"); got != wantMiss {
		t.Fatalf("cache-miss event count = %d, want %d", got, wantMiss)
	}
	if got := handler.eventCount("cache-hit"); got != wantHit {
		t.Fatalf("cache-hit event count = %d, want %d", got, wantHit)
	}
}

func requireBundledBootHandle(t *testing.T, pr pluginResult, name string) *plugin.ManagedPlugin {
	t.Helper()

	mp, ok := pr.pluginMgr.GetPlugin(name)
	if !ok {
		t.Fatalf("plugin %q was not loaded", name)
	}
	if mp.Discovered.Manifest == nil {
		t.Fatalf("plugin %q loaded with nil manifest", name)
	}
	return mp
}

func assertBundledBootMaterializedHandle(t *testing.T, pr pluginResult, name, cacheRoot string) string {
	t.Helper()

	mp := requireBundledBootHandle(t, pr, name)
	if mp.Discovered.Source != plugin.SourceBundled {
		t.Fatalf("plugin %q source = %q, want %q", name, mp.Discovered.Source, plugin.SourceBundled)
	}
	if mp.Discovered.Dir == "" {
		t.Fatalf("bundled plugin %q Dir is empty", name)
	}
	if !pathHasPrefix(mp.Discovered.Dir, cacheRoot) {
		t.Fatalf("bundled plugin %q Dir = %q, want under cache root %q", name, mp.Discovered.Dir, cacheRoot)
	}
	return mp.Discovered.Dir
}

func bundledBootHasEmbeddedDuplicate(t *testing.T, name string) bool {
	t.Helper()

	found, err := plugin.DiscoverEmbedded()
	if err != nil {
		t.Fatalf("DiscoverEmbedded: %v", err)
	}
	for _, dp := range found {
		if dp.Manifest != nil && dp.Manifest.Name == name {
			return true
		}
	}
	return false
}

func pathHasPrefix(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && rel != ".."
}

func writeBundledBootManifest(t *testing.T, root, source, name string) {
	t.Helper()

	pluginDir := filepath.Join(root, source, name)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	manifest := fmt.Sprintf(`name: %s
version: 1.0.0
transport: stdio
binary: test
components:
  gates:
    enabled: true
`, name)
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

func TestBundledLoaderBoot_MaterializesOnce(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	handler := installBundledBootLogger(t)
	cacheRoot := filepath.Join(t.TempDir(), "cache")
	projectRoot := t.TempDir()
	bundledName := bundledBootManifestName(t)

	setBundledBootEnv(t, cacheRoot)
	pr := initBundledBootPlugins(t, projectRoot)

	assertBundledBootCacheEvents(t, handler, 1, 0)
	if bundledBootHasEmbeddedDuplicate(t, bundledName) {
		// Bundled takes precedence over embedded in discovery. The bundled binary
		// shadows the embedded stub, so the plugin is loaded as SourceBundled.
		mp := requireBundledBootHandle(t, pr, bundledName)
		if mp.Discovered.Source != plugin.SourceBundled {
			t.Fatalf("expected %q to be loaded from bundled source (bundled > embedded), got %q", bundledName, mp.Discovered.Source)
		}
		return
	}
	assertBundledBootMaterializedHandle(t, pr, bundledName, cacheRoot+"-v2")
}

func TestBundledLoaderBoot_SecondBootReusesCache(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	handler := installBundledBootLogger(t)
	cacheRoot := filepath.Join(t.TempDir(), "cache")
	projectRoot := t.TempDir()
	bundledName := bundledBootManifestName(t)

	setBundledBootEnv(t, cacheRoot)
	first := initBundledBootPlugins(t, projectRoot)
	firstDir := ""
	if !bundledBootHasEmbeddedDuplicate(t, bundledName) {
		firstDir = assertBundledBootMaterializedHandle(t, first, bundledName, cacheRoot+"-v2")
	}

	handler.reset()
	second := initBundledBootPlugins(t, projectRoot)

	assertBundledBootCacheEvents(t, handler, 0, 1)
	if bundledBootHasEmbeddedDuplicate(t, bundledName) {
		// Bundled takes precedence over embedded. Bundled shadows the embedded stub;
		// plugin loads from bundled source on warm cache boot too.
		mp := requireBundledBootHandle(t, second, bundledName)
		if mp.Discovered.Source != plugin.SourceBundled {
			t.Fatalf("expected %q to be loaded from bundled source on warm boot (bundled > embedded), got %q", bundledName, mp.Discovered.Source)
		}
		return
	}
	secondDir := assertBundledBootMaterializedHandle(t, second, bundledName, cacheRoot+"-v2")
	if secondDir != firstDir {
		t.Fatalf("bundled plugin Dir changed across warm boot: first %q second %q", firstDir, secondDir)
	}
}

func TestBundledLoaderBoot_ProjectLocalPreemptsBundled(t *testing.T) {
	installBundledBootLogger(t)
	cacheRoot := filepath.Join(t.TempDir(), "cache")
	projectRoot := t.TempDir()
	bundledName := bundledBootManifestName(t)
	writeBundledBootManifest(t, projectRoot, filepath.Join(".weft", "plugins"), bundledName)

	setBundledBootEnv(t, cacheRoot)
	pr := initBundledBootPlugins(t, projectRoot)

	mp := requireBundledBootHandle(t, pr, bundledName)
	if mp.Discovered.Source != plugin.SourceProject {
		t.Fatalf("plugin %q source = %q, want %q", bundledName, mp.Discovered.Source, plugin.SourceProject)
	}
}

func TestBundledLoaderBoot_UserInstalledPreemptsBundled(t *testing.T) {
	installBundledBootLogger(t)
	cacheRoot := filepath.Join(t.TempDir(), "cache")
	projectRoot := t.TempDir()
	home := t.TempDir()
	bundledName := bundledBootManifestName(t)
	writeBundledBootManifest(t, home, filepath.Join(".weft", "plugins"), bundledName)

	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", cacheRoot)
	dbPath := filepath.Join(t.TempDir(), "weft.db")
	pr := initPlugins(t.Context(), dbPath, projectRoot, &config.Config{}, "", capability.New(), nil)
	t.Cleanup(func() {
		_ = pr.pluginMgr.Close()
	})

	mp := requireBundledBootHandle(t, pr, bundledName)
	if mp.Discovered.Source != plugin.SourceUser {
		t.Fatalf("plugin %q source = %q, want %q", bundledName, mp.Discovered.Source, plugin.SourceUser)
	}
}

// TestBundledLoader_NoShortCircuitInComposition verifies that initPlugins does
// not short-circuit the unified plugin load path with source-specific branches.
//
// The embedded in-process transport was removed in an earlier change. initPlugins
// must NOT branch on SourceEmbedded (all plugins go through the unified Load
// path) and must NOT contain SourceBundled-specific branches (bundled vs embedded
// precedence comes from DiscoverAllIncludingDisabled via DiscoverEnabled).
// Hard-coded cache paths are also forbidden.
func TestBundledLoader_NoShortCircuitInComposition(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	appPluginsPath := filepath.Join(filepath.Dir(thisFile), "app_plugins.go")
	data, err := os.ReadFile(appPluginsPath)
	if err != nil {
		t.Fatalf("read %s: %v", appPluginsPath, err)
	}
	body := initPluginsBody(t, string(data))

	// The embedded branch must NOT exist — all plugins use the unified load path.
	if strings.Contains(body, "SourceEmbedded") {
		t.Fatal("initPlugins body must not branch on SourceEmbedded after removal of embedded transport")
	}
	for _, forbidden := range []string{
		"== plugin.SourceBundled",
		"!= plugin.SourceBundled",
		"== SourceBundled",
		"!= SourceBundled",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("initPlugins contains bundled-specific branch %q", forbidden)
		}
	}
	for _, forbidden := range []string{
		"cache/bundled-plugins-v2",
		"bundled-plugins",
	} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("app_plugins.go contains hard-coded bundled cache path literal %q", forbidden)
		}
	}
}

func initPluginsBody(t *testing.T, source string) string {
	t.Helper()

	start := strings.Index(source, "func initPlugins(")
	if start < 0 {
		t.Fatal("func initPlugins not found")
	}
	open := strings.Index(source[start:], "{")
	if open < 0 {
		t.Fatal("func initPlugins opening brace not found")
	}
	open += start

	depth := 0
	for i := open; i < len(source); i++ {
		switch source[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return source[open : i+1]
			}
		}
	}
	t.Fatal("func initPlugins closing brace not found")
	return ""
}
