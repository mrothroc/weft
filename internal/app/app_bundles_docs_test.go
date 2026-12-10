package app

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
)

// TestRegisterBundleDocs_PopulatesGlobalRegistry proves that the shared
// declaration reader (readDocDeclarations) makes a plugin's bundle.docs topic
// resolvable through docs.GetExcluding — the exact lookup the CLI docs commands
// use. Only the reading is shared: the CLI scan's registerBundleDocs publishes
// via RegisterPluginTopicWithSource, while the app-boot path's
// docManifestSource.publish publishes via ReplacePluginTopicSet. This test calls
// registerBundleDocs directly, so it exercises the CLI arm. A unique topic name
// avoids colliding with topics other tests register into the shared global
// registry.
func TestRegisterBundleDocs_PopulatesGlobalRegistry(t *testing.T) {
	const (
		pluginName = "test-docs-plugin"
		topic      = "register-bundle-docs-fixture-topic"
		path       = "docs/fixture.md"
		body       = "# Fixture Topic\n\nbody served from a plugin bundle.\n"
		updated    = "# Fixture Topic\n\nupdated body served from disk.\n"
	)

	bundle := &plugin.Bundle{
		Docs: []plugin.BundleDoc{{
			Topic:       topic,
			Path:        path,
			Description: "fixture bundle doc",
		}},
	}
	root := t.TempDir()
	docPath := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(docPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	readFile := func(p string) ([]byte, error) {
		if p != path {
			t.Fatalf("readFile got %q, want %q", p, path)
		}
		return os.ReadFile(filepath.Join(root, p))
	}

	// Precondition: topic is not yet resolvable.
	if _, ok := docs.GetExcluding(topic, "", nil); ok {
		t.Fatalf("topic %q unexpectedly already registered before test", topic)
	}

	got := registerBundleDocs(bundle, pluginName, readFile)
	if len(got) != 1 || got[0].Topic != topic || got[0].Content != body {
		t.Fatalf("registerBundleDocs returned %+v, want one PluginDoc for %q with body", got, topic)
	}
	if got[0].Path != path || got[0].ReadFile == nil {
		t.Fatalf("registerBundleDocs did not retain live source: path=%q, reader_nil=%t", got[0].Path, got[0].ReadFile == nil)
	}

	content, ok := docs.GetExcluding(topic, "", nil)
	if !ok {
		t.Fatalf("docs.GetExcluding(%q) not found after registerBundleDocs; CLI docs path would return not-found", topic)
	}
	if content != body {
		t.Fatalf("docs.GetExcluding(%q) = %q, want %q", topic, content, body)
	}

	// The registry retains the bundle reader, so the CLI/MCP lookup path sees a
	// replacement on disk without re-registering or restarting the app.
	if err := os.WriteFile(docPath, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	content, ok = docs.GetExcluding(topic, "", nil)
	if !ok {
		t.Fatalf("docs.GetExcluding(%q) not found after file rewrite", topic)
	}
	if content != updated {
		t.Fatalf("docs.GetExcluding(%q) = %q after rewrite, want %q", topic, content, updated)
	}

	// Idempotent: registering again does not duplicate the topic in the list.
	registerBundleDocs(bundle, pluginName, readFile)
	count := 0
	for _, tp := range docs.TopicsExcluding(nil) {
		if tp.Name == topic {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("topic %q listed %d times after re-register, want 1 (idempotency broken)", topic, count)
	}
}
