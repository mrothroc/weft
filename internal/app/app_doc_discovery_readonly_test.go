package app

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

// docsSnapshotEntry retains one topic's rendered body and full provenance,
// including the bundled comparison the CLI docs command attaches.
type docsSnapshotEntry struct {
	Content    string
	Provenance docs.Provenance
}

// docsProvenanceSnapshot captures every globally registered topic as the CLI
// docs command serves it: resolved body, rendered body, and full provenance.
func docsProvenanceSnapshot(t *testing.T) map[string]docsSnapshotEntry {
	t.Helper()
	out := map[string]docsSnapshotEntry{}
	for _, topic := range docs.TopicsExcluding(nil) {
		resolved, ok := docs.Resolve(topic.Name, "", nil)
		if !ok {
			t.Fatalf("topic %q is listed but not resolvable", topic.Name)
		}
		resolved.Provenance.BundledComparison, resolved.Provenance.BundledReference, resolved.Provenance.ComparisonReason = CompareBundledDoc(topic.Name, resolved.Content)
		rendered, err := docs.Render(topic.Name, resolved.Content, docs.CLI)
		if err != nil {
			t.Fatalf("render %q: %v", topic.Name, err)
		}
		resolved.Provenance.RenderedSHA256 = docs.Digest(rendered)
		out[topic.Name] = docsSnapshotEntry{Content: rendered, Provenance: resolved.Provenance}
	}
	return out
}

func snapshotKeys(snapshot map[string]docsSnapshotEntry) []string {
	keys := make([]string, 0, len(snapshot))
	for key := range snapshot {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// TestRegisterDiscoveredPluginDocsReadOnlyMatchesMaterialized proves the
// read-only discovery used by `weft docs` and the docs-only MCP server serves
// exactly what the materializing discovery serves for the same bundled tree:
// the same topic set, byte-identical bodies, and identical provenance including
// the bundled source and rank. The read-only path skips bundled-cache
// materialization, so this is the parity proof that skipping the write changes
// no documentation.
func TestRegisterDiscoveredPluginDocsReadOnlyMatchesMaterialized(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}

	// Read-only registry, the path the sandboxed commands use.
	if err := RegisterDiscoveredPluginDocs(root); err != nil {
		t.Fatal(err)
	}
	readOnly := docsProvenanceSnapshot(t)

	// Materializing registry over the same bundled weft-local. registerBundleDocs
	// is the exact publication step both paths share.
	discovered, err := plugin.DiscoverAllIncludingDisabled(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, dp := range discovered {
		if dp.Manifest == nil || dp.Manifest.Bundle == nil {
			continue
		}
		registerBundleDocs(dp.Manifest.Bundle, dp.Manifest.Name, dp.ReadFile, docSource(dp))
	}
	materialized := docsProvenanceSnapshot(t)

	// The fixture must exercise the bundled tier. Otherwise the embedded fallback
	// would make the two paths agree vacuously.
	bundled, ok := readOnly["design-documents"]
	if !ok {
		t.Fatal("design-documents missing from the read-only snapshot")
	}
	wantRank := plugin.PluginSourceRank(plugin.SourceBundled)
	if bundled.Provenance.Source != plugin.SourceBundled || bundled.Provenance.SourceRank == nil || *bundled.Provenance.SourceRank != wantRank {
		t.Fatalf("fixture does not exercise the bundled tier: source=%q source_rank=%v (run make build so the staged bundled plugin is real)",
			bundled.Provenance.Source, bundled.Provenance.SourceRank)
	}
	if bundled.Provenance.BundledComparison != "same" {
		t.Fatalf("bundled reference comparison = %q, want same", bundled.Provenance.BundledComparison)
	}

	if len(readOnly) != len(materialized) {
		t.Fatalf("topic count differs: read-only=%d materialized=%d\nread-only: %s\nmaterialized: %s",
			len(readOnly), len(materialized), strings.Join(snapshotKeys(readOnly), ", "), strings.Join(snapshotKeys(materialized), ", "))
	}
	for topic, want := range materialized {
		got, ok := readOnly[topic]
		if !ok {
			t.Fatalf("read-only snapshot is missing materialized topic %q", topic)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("topic %q differs:\nread-only:    %+v\nmaterialized: %+v", topic, got, want)
		}
	}
}
