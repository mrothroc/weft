package app

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

func writePublicationFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// Capture only fixture topics; request-time inventory timestamps are not bodies.
func capturePublicationFixture(t *testing.T, tool *mcp.DocsTool, expected map[string]string) string {
	t.Helper()
	listing, bad := docRefreshCall(t, tool, "list", "")
	if bad {
		t.Fatal(listing)
	}
	var names []string
	for _, line := range strings.Split(listing, "\n") {
		if !strings.HasPrefix(line, "- **") {
			continue
		}
		name := strings.SplitN(strings.TrimPrefix(line, "- **"), "**", 2)[0]
		if strings.HasPrefix(name, "catalog-") || strings.HasPrefix(name, "publication-") {
			names = append(names, name)
		}
	}
	wantNames := make([]string, 0, len(expected))
	for name, want := range expected {
		wantNames = append(wantNames, name)
		body, failed := docRefreshCall(t, tool, "get", name)
		if failed || body != want {
			t.Fatalf("%s body=%q error=%v want %q", name, body, failed, want)
		}
	}
	sort.Strings(names)
	sort.Strings(wantNames)
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("topic set=%q want %q\n%s", names, wantNames, listing)
	}
	return listing
}

func TestBundleDocsPublicationCharacterization(t *testing.T) {
	for _, mode := range []string{"live manifest and body", "body only", "empty snapshot"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			project := t.TempDir()
			pm := plugin.NewPluginManager()
			dirs, manifests := map[string]string{}, map[string]string{}
			want := map[string]string{}
			for _, name := range []string{"publication-assets", "publication-a", "publication-b"} {
				dir := filepath.Join(project, ".weft", "plugins", name)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				topic := "catalog-" + strings.TrimPrefix(name, "publication-")
				manifest := fmt.Sprintf("name: %s\nversion: 1.0.0\ntransport: stdio\nbinary: unused\nbundle:\n  docs:\n    - {topic: %s, description: ORIGINAL, path: body.md}\n", name, topic)
				if name != "publication-assets" {
					manifest += "  tools:\n    - {name: collision, schema: {type: object}}\n"
				}
				if name == "publication-a" {
					manifest += "    - {name: steady, schema: {type: object}}\n"
				}
				writePublicationFixture(t, filepath.Join(dir, "plugin.yaml"), manifest)
				body := "Body " + name + ": {{invoke \"probe\" \"inspect\"}}\n"
				rendered := "Body " + name + ": probe action=inspect\n"
				if mode == "empty snapshot" && name == "publication-assets" {
					body, rendered = "", ""
				}
				writePublicationFixture(t, filepath.Join(dir, "body.md"), body)
				parsed, err := plugin.ParseManifest([]byte(manifest))
				if err != nil {
					t.Fatal(err)
				}
				if name != "publication-assets" {
					parsed.Components.Set(name, &plugin.Component{Enabled: true})
				}
				pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: parsed, Dir: dir, Source: plugin.SourceProject, ReadFile: func(path string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, path)) }}, stubTransport{})
				dirs[name], manifests[name] = dir, manifest
				want[topic], want[name+":"+topic] = rendered, rendered
				scope := docs.PluginDocScope{Owner: name, Tier: plugin.SourceProject, Rank: 4}
				t.Cleanup(func() { docs.ReplacePluginTopicSet(scope, nil) })
			}
			if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
				t.Fatal(err)
			}
			tool := mcp.NewDocsTool("")
			RegisterManagedPluginDocs(pm, tool, nil, project)
			beforeTools := selectFinalBundleTools(pm, nil, nil)
			if len(beforeTools) != 1 || beforeTools[0].Name != "steady" || beforeTools[0].OwnerPlugin != "publication-a" || len(SelectActiveBundleTools(pm)) != 3 {
				t.Fatalf("same-rank collision fixture broken: %v", beforeTools)
			}
			before := capturePublicationFixture(t, tool, want)
			name := "publication-assets"
			oldDigest := docs.Digest(manifests[name])
			if !strings.Contains(before, "source_sha256="+oldDigest) {
				t.Fatal(before)
			}
			switch mode {
			case "live manifest and body":
				updated := strings.ReplaceAll(manifests[name], "ORIGINAL, path: body.md", "UPDATED, path: new.md")
				writePublicationFixture(t, filepath.Join(dirs[name], "new.md"), "New exact body\n")
				writePublicationFixture(t, filepath.Join(dirs[name], "plugin.yaml"), updated)
				want["catalog-assets"], want[name+":catalog-assets"] = "New exact body\n", "New exact body\n"
				listing := capturePublicationFixture(t, tool, want)
				if docs.Digest(updated) == oldDigest || !strings.Contains(listing, "source_sha256="+docs.Digest(updated)) || !strings.Contains(listing, "**catalog-assets**: UPDATED") {
					t.Fatal(listing)
				}
			case "body only":
				writePublicationFixture(t, filepath.Join(dirs[name], "body.md"), "Body changed alone\n")
				want["catalog-assets"], want[name+":catalog-assets"] = "Body changed alone\n", "Body changed alone\n"
				if listing := capturePublicationFixture(t, tool, want); !strings.Contains(listing, "source_sha256="+oldDigest) {
					t.Fatal(listing)
				}
			case "empty snapshot":
				if err := os.Remove(filepath.Join(dirs[name], "body.md")); err != nil {
					t.Fatal(err)
				}
				if listing := capturePublicationFixture(t, tool, want); !strings.Contains(listing, "SNAPSHOT publication-assets") {
					t.Fatal(listing)
				}
			}
			if after := selectFinalBundleTools(pm, nil, nil); !reflect.DeepEqual(beforeTools, after) {
				t.Fatalf("doc refresh changed tools: before=%+v after=%+v", beforeTools, after)
			}
		})
	}
}
