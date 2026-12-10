package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

func TestProtocolOnlyDocsRefresh(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	local, higher := loadCompositionManifests(t)
	// Register while ordinary ownership is still available.
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: local, Source: plugin.SourceEmbedded, ReadFile: func(string) ([]byte, error) { return []byte("local topic body"), nil },
	}, stubTransport{})
	reconcile := func() {
		t.Helper()
		if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	tool := mcp.NewDocsTool("")
	RegisterManagedPluginDocs(pm, tool, nil, root)
	t.Cleanup(func() {
		docs.ReplacePluginTopicSet(docs.PluginDocScope{Owner: local.Name, Tier: plugin.SourceEmbedded, Rank: plugin.PluginSourceRank(plugin.SourceEmbedded)}, nil)
	})
	var want []string
	for _, doc := range local.Bundle.Docs {
		want = append(want, local.Name+":"+doc.Topic)
	}
	if len(want) == 0 {
		t.Fatal("fixture needs declared local topics")
	}
	slices.Sort(want)
	assertTopics := func(expected []string) {
		t.Helper()
		body, bad := docRefreshCall(t, tool, "list", "")
		if bad {
			t.Fatal(body)
		}
		var got []string
		for _, line := range strings.Split(body, "\n") {
			if name, ok := strings.CutPrefix(line, "- **"+local.Name+":"); ok {
				topic, _, _ := strings.Cut(name, "**")
				got = append(got, local.Name+":"+topic)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, expected) {
			t.Errorf("protocol_only docs topic set = %v, want %v", got, expected)
		}
	}
	assertTopics(want)
	if body, bad := docRefreshCall(t, tool, "get", want[0]); bad || body == "" {
		t.Fatalf("initial qualified topic = %q, bad = %t", body, bad)
	}
	higher.Bundle.Tools = toolBundle("higher-tool").Tools
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: higher, Source: plugin.SourceUser, ReadFile: fakeReadFile}, stubTransport{})
	reconcile()
	if names := toolNamesFromActive(SelectActiveBundleTools(pm)); !slices.Equal(names, []string{"higher-tool"}) {
		t.Errorf("protocol_only runtime tool set = %v", names)
	}
	if owned := componentsOwnedBy(local.Name, pm.OwnershipSnapshot()); !slices.Equal(owned, []string{"git_host"}) {
		t.Fatalf("local retained components = %v", owned)
	}
	for _, name := range want {
		if body, bad := docRefreshCall(t, tool, "get", name); !bad {
			t.Errorf("protocol_only docs retained cached topic %s: %q", name, body)
		}
	}
	assertTopics(nil)
}

func TestProtocolOnlyDiscoveredDocsAndRefusals(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, ".weft", "plugins", "docs-probe")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = "name: docs-probe\nversion: 1.0.0\ntransport: stdio\nbinary: unused\ncomponents:\n  dialogue: {enabled: true%s}\nbundle:\n  docs:\n    - {topic: protocol-probe, path: topic.md}\n  tools:\n    - {name: protocol-probe, schema: {type: object}}\n"
	write := func(marker string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(strings.Replace(manifest, "%s", marker, 1)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "topic.md"), []byte("ordinary documentation"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		docs.ReplacePluginTopicSet(docs.PluginDocScope{Owner: "docs-probe", Tier: plugin.SourceProject, Rank: plugin.PluginSourceRank(plugin.SourceProject)}, nil)
	})
	write("")
	if err := RegisterDiscoveredPluginDocs(root); err != nil {
		t.Fatal(err)
	}
	assertAdmissionBody(t, "docs-probe", "protocol-probe", "ordinary documentation", true, "ordinary control")
	write(", protocol_only: true")
	if err := RegisterDiscoveredPluginDocs(root); err != nil {
		t.Fatal(err)
	}
	t.Run("withdraw docs", func(t *testing.T) {
		assertAdmissionBody(t, "docs-probe", "protocol-probe", "", false, "protocol_only CLI docs withdrew published topic")
	})
	t.Run("refuse tools", func(t *testing.T) {
		inventory, err := plugin.Discover(root)
		if err != nil {
			t.Fatal(err)
		}
		tools, err := projectlessBundleTools(inventory, nil, &plugin.ProtocolError{Code: "NOT_FOUND"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Definition().Name)
		}
		if !slices.Equal(names, []string{"quest"}) {
			t.Fatalf("protocol_only projectless refusal set = %v", names)
		}
	})
}
