package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/timefmt"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

func docRefreshCall(t *testing.T, tool *mcp.DocsTool, action, topic string) (string, bool) {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": action, "topic": topic}
	r, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return r.Content[0].(gomcp.TextContent).Text, r.IsError
}

func docRefreshFixture(t *testing.T) (*mcp.DocsTool, string, func(string)) {
	t.Helper()
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	dir := filepath.Join(project, ".weft", "plugins", "refreshprobe")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(declarations string) {
		t.Helper()
		body := "name: refreshprobe\nversion: 1.0.0\ntransport: stdio\nbinary: unused\nbundle:\n  docs:\n" + declarations
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("    - {topic: refresh-stable, description: ORIGINAL, path: stable.md}\n    - {topic: refresh-doomed, description: DOOMED, path: doomed.md}\n")
	for _, name := range []string{"stable", "doomed", "new"} {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(name+" body"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin(manifest.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Dir: dir, Source: plugin.SourceProject, ReadFile: func(path string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, path)) }}})
	tool := mcp.NewDocsTool("")
	RegisterManagedPluginDocs(pm, tool, nil, project)
	t.Cleanup(func() {
		docs.ReplacePluginTopicSet(docs.PluginDocScope{Owner: manifest.Name, Tier: plugin.SourceProject, Rank: 4}, nil)
	})
	return tool, dir, write
}

// Both mutation arms use this complete bare+qualified catalog assertion.
func assertRefreshCatalog(t *testing.T, tool *mcp.DocsTool, expected []string, failure string) {
	t.Helper()
	listing, bad := docRefreshCall(t, tool, "list", "")
	if bad {
		t.Fatal(listing)
	}
	var actual []string
	for _, line := range strings.Split(listing, "\n") {
		if strings.HasPrefix(line, "- **refresh-") || strings.HasPrefix(line, "- **refreshprobe:refresh-") {
			actual = append(actual, line)
		}
	}
	sort.Strings(actual)
	sort.Strings(expected)
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("%s\ngot %q\nwant %q", failure, actual, expected)
	}
}

func TestTopicSetRefreshCatalog(t *testing.T) {
	tool, _, write := docRefreshFixture(t)
	assertRefreshCatalog(t, tool, []string{"- **refresh-stable**: ORIGINAL", "- **refresh-doomed**: DOOMED", "- **refreshprobe:refresh-stable**: ORIGINAL", "- **refreshprobe:refresh-doomed**: DOOMED"}, "topic-set refresh overreach: observable catalog lost a declared topic")
	write("    - {topic: refresh-stable, description: MUTATED, path: stable.md}\n    - {topic: refresh-new, description: NEW, path: new.md}\n")
	assertRefreshCatalog(t, tool, []string{"- **refresh-stable**: MUTATED", "- **refresh-new**: NEW", "- **refreshprobe:refresh-stable**: MUTATED", "- **refreshprobe:refresh-new**: NEW"}, "topic-set refresh missing: observable catalog differs from changed manifest")
}

func TestTopicSetRefreshDirectGetsAndFallback(t *testing.T) {
	tool, dir, write := docRefreshFixture(t)
	for _, prefix := range []string{"", "refreshprobe:"} {
		body, bad := docRefreshCall(t, tool, "get", prefix+"refresh-stable")
		if bad || body != "stable body" {
			t.Fatalf("initial %s: %q error=%v", prefix, body, bad)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stable.md"), []byte("live body"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", "refreshprobe:"} {
		body, bad := docRefreshCall(t, tool, "get", prefix+"refresh-stable")
		if bad || body != "live body" {
			t.Fatalf("live %s: %q error=%v", prefix, body, bad)
		}
	}
	write("    - {topic: refresh-stable, description: MOVED, path: missing.md}\n    - {topic: refresh-unreadable, description: NEW, path: missing.md}\n")
	for _, prefix := range []string{"", "refreshprobe:"} {
		body, bad := docRefreshCall(t, tool, "get", prefix+"refresh-stable")
		if bad || body != "live body" {
			t.Fatalf("AC3 fallback must be FOUND on %q: %q error=%v", prefix, body, bad)
		}
		for _, name := range []string{"refresh-doomed", "refresh-unreadable"} {
			_, bad = docRefreshCall(t, tool, "get", prefix+name)
			if !bad {
				t.Fatalf("unexpected FOUND: %s%s", prefix, name)
			}
		}
	}
	listing, _ := docRefreshCall(t, tool, "list", "")
	if !strings.Contains(listing, "served set incomplete or body fallback") {
		t.Fatal(listing)
	}
	write("    - {topic: refresh-stable, description: EMPTY, path: empty.md}\n")
	if err := os.WriteFile(filepath.Join(dir, "empty.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	docRefreshCall(t, tool, "list", "")
	if err := os.Remove(filepath.Join(dir, "empty.md")); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", "refreshprobe:"} {
		body, bad := docRefreshCall(t, tool, "get", prefix+"refresh-stable")
		if bad || body != "" {
			t.Fatalf("empty snapshot lost: %q %v", body, bad)
		}
	}
}

func TestTopicSetRefreshManifestFailuresAndInventory(t *testing.T) {
	tool, dir, write := docRefreshFixture(t)
	listing, _ := docRefreshCall(t, tool, "list", "")
	if !strings.Contains(listing, "CURRENT refreshprobe") {
		t.Fatal(listing)
	}
	for _, data := range []string{"[broken", "name: changed\nversion: 1.0.0\ntransport: stdio\nbinary: unused\n"} {
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		listing, _ = docRefreshCall(t, tool, "list", "")
		if !strings.Contains(listing, "SNAPSHOT refreshprobe") || !strings.Contains(listing, "refresh-doomed") {
			t.Fatal(listing)
		}
	}
	write("    - {topic: refresh-stable, description: SAMEBYTE, path: stable.md}\n")
	path := filepath.Join(dir, "plugin.yaml")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	docRefreshCall(t, tool, "list", "")
	write("    - {topic: refresh-stable, description: EDITBYTE, path: stable.md}\n")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	listing, _ = docRefreshCall(t, tool, "list", "")
	if !strings.Contains(listing, "EDITBYTE") {
		t.Fatal("same-size preserved-mtime edit missed")
	}
	added := filepath.Join(filepath.Dir(dir), "new-plugin")
	if err := os.Mkdir(added, 0700); err != nil {
		t.Fatal(err)
	}
	listing, _ = docRefreshCall(t, tool, "list", "")
	if !strings.Contains(listing, "added project/new-plugin") {
		t.Fatal(listing)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	listing, _ = docRefreshCall(t, tool, "list", "")
	if !strings.Contains(listing, "removed project/refreshprobe") || !strings.Contains(listing, "SNAPSHOT refreshprobe") {
		t.Fatal(listing)
	}
	body, bad := docRefreshCall(t, tool, "get", "refreshprobe:refresh-stable")
	if bad || body != "stable body" {
		t.Fatalf("vanished dir fallback: %q %v", body, bad)
	}
}

func TestTopicSetRefreshInitiallyEmptyAndUnknownAge(t *testing.T) {
	tool, dir, write := docRefreshFixture(t)
	write("")
	docRefreshCall(t, tool, "list", "")
	write("    - {topic: refresh-new, description: NEW, path: new.md}\n")
	body, bad := docRefreshCall(t, tool, "get", "refreshprobe:refresh-new")
	if bad || body != "new body" {
		t.Fatal(body, bad)
	}
	s := &docManifestSource{dp: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "unknown"}, Source: plugin.SourceUser, Dir: filepath.Join(dir, "absent")}}
	if line, _ := s.refresh(nil); !strings.HasPrefix(line, "INDETERMINATE ") || !strings.Contains(line, "snapshot_at=unknown source_sha256=unknown") || strings.Contains(line, "observed_at=") {
		t.Fatal(line)
	}
	s.dp.Source = plugin.SourceEmbedded
	if line, _ := s.refresh(nil); !strings.HasPrefix(line, "BUILD-BOUND ") || !strings.Contains(line, "read_mode=embedded snapshot_at=unknown source_sha256=unknown") || strings.Contains(line, "observed_at=") {
		t.Fatal(line)
	}
}

func TestTopicSetRefreshJSONFromEmptyBootAndDisabled(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	data := `{"name":"json-refresh","version":"1.0.0","entry_point":"unused","bundle":{"docs":[]}}`
	pkg, err := plugin.ParsePackageManifest([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "plugin.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin(pkg.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: pkg.ToManifest(), PackageJSON: pkg, Dir: root, Source: plugin.SourceUser, ReadFile: func(path string) ([]byte, error) { return os.ReadFile(filepath.Join(root, path)) }}})
	tool := mcp.NewDocsTool("")
	RegisterManagedPluginDocs(pm, tool, nil, t.TempDir())
	defer docs.ReplacePluginTopicSet(docs.PluginDocScope{Owner: pkg.Name, Tier: plugin.SourceUser, Rank: 3}, nil)
	if err := os.WriteFile(filepath.Join(root, "new.md"), []byte("json body"), 0600); err != nil {
		t.Fatal(err)
	}
	data = `{"name":"json-refresh","version":"1.0.0","entry_point":"unused","bundle":{"docs":[{"topic":"json-fresh","description":"added","path":"new.md"}]}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"json-fresh", "json-refresh:json-fresh"} {
		body, bad := docRefreshCall(t, tool, "get", name)
		if bad || body != "json body" {
			t.Fatal(name, body, bad)
		}
	}
	disabled := mcp.NewDocsToolWithDisabled("", map[string]struct{}{pkg.Name: {}})
	RegisterManagedPluginDocs(pm, disabled, []string{pkg.Name}, t.TempDir())
	listing, _ := docRefreshCall(t, disabled, "list", "")
	if strings.Contains(listing, "json-refresh") || strings.Contains(listing, "json-fresh") {
		t.Fatal("disabled owner visible", listing)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	listing, _ = docRefreshCall(t, tool, "list", "")
	if !strings.Contains(listing, "SNAPSHOT json-refresh") {
		t.Fatal(listing)
	}
}

func TestTopicSetRefreshUnknownProjectInventory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		roots []string
		want  bool
	}{
		{"omitted", nil, true},
		{"empty positional root", []string{""}, true},
		{"known root", []string{t.TempDir()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			tool := mcp.NewDocsTool("")
			RegisterManagedPluginDocs(plugin.NewPluginManager(), tool, nil, tc.roots...)
			listing, bad := docRefreshCall(t, tool, "list", "")
			line := "INDETERMINATE project inventory fallback_reason=\"project root was not supplied\""
			if bad || strings.Contains(listing, line) != tc.want {
				t.Fatalf("unknown project inventory: want diagnostic=%v error=%v\n%s", tc.want, bad, listing)
			}
		})
	}
}

// Exercise the rendered scope, including baseline failures that later recover.
func TestPluginInventorySnapshotAge(t *testing.T) {
	for _, mode := range []string{"known", "baseline error", "HOME unavailable", "project unknown"} {
		t.Run(mode, func(t *testing.T) {
			home, project := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			broken := filepath.Join(home, ".weft")
			switch mode {
			case "baseline error":
				if err := os.WriteFile(broken, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			case "HOME unavailable":
				t.Setenv("HOME", "")
			case "project unknown":
				project = ""
			}
			before := time.Now()
			tool := mcp.NewDocsTool("")
			RegisterManagedPluginDocs(plugin.NewPluginManager(), tool, nil, project)
			after := time.Now()
			if mode == "baseline error" {
				if err := os.Remove(broken); err != nil {
					t.Fatal(err)
				}
			}
			var previous string
			for range 2 {
				listing, bad := docRefreshCall(t, tool, "list", "")
				var scope string
				for _, line := range strings.Split(listing, "\n") {
					if strings.HasPrefix(line, "Scope:") {
						scope = line
					}
				}
				if mode != "known" {
					if bad || !strings.HasPrefix(scope, "Scope: INDETERMINATE plugin inventory snapshot_at=unknown;") {
						t.Fatalf("plugin-set age overclaim: unobtainable baseline must render INDETERMINATE snapshot_at=unknown")
					}
				} else {
					prefix := "Scope: SNAPSHOT plugin inventory snapshot_at="
					stamp, _, _ := strings.Cut(strings.TrimPrefix(scope, prefix), ";")
					parsed, err := time.Parse(time.RFC3339Nano, stamp)
					if bad || !strings.HasPrefix(scope, prefix) || err != nil || parsed.Before(before) || parsed.After(after) || stamp != timefmt.Format(parsed) {
						t.Fatalf("plugin-set age missing: successful baseline must render SNAPSHOT with its recorded snapshot_at")
					}
				}
				if previous != "" && previous != scope {
					t.Fatalf("plugin-set baseline timestamp changed across requests: %s -> %s", previous, scope)
				}
				previous = scope
			}
		})
	}
}
