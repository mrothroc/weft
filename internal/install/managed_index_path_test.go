package install

import (
	"os"
	"path/filepath"
	"testing"
)

// TestManagedIndexPath_PerClientPerScope pins the managed-index location for
// every client × scope. The codex/project case is the one a naive
// hardcoded-`.weft-managed-index.json` implementation gets wrong (it lives at
// <root>/.weft/codex-managed-index.json — different directory AND filename), so
// covering only claude-code would miss exactly the case designed to break.
func TestManagedIndexPath_PerClientPerScope(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := "/repo"

	cases := []struct {
		client string
		scope  Scope
		want   string
	}{
		{"claude-code", ScopeUser, filepath.Join(home, ".claude", ".weft-managed-index.json")},
		{"claude-code", ScopeProject, filepath.Join(root, ".claude", ".weft-managed-index.json")},
		{"cursor", ScopeUser, filepath.Join(home, ".cursor", ".weft-managed-index.json")},
		{"cursor", ScopeProject, filepath.Join(root, ".cursor", ".weft-managed-index.json")},
		{"gemini", ScopeUser, filepath.Join(home, ".gemini", ".weft-managed-index.json")},
		{"gemini", ScopeProject, filepath.Join(root, ".gemini", ".weft-managed-index.json")},
		{"opencode", ScopeUser, filepath.Join(home, ".config", "opencode", ".weft-managed-index.json")},
		{"opencode", ScopeProject, filepath.Join(root, ".opencode", ".weft-managed-index.json")},
		{"pi", ScopeUser, filepath.Join(home, ".pi", "agent", ".weft-managed-index.json")},
		{"pi", ScopeProject, filepath.Join(root, ".pi", ".weft-managed-index.json")},
		// Codex asymmetry: user scope co-locates with AGENTS.md under
		// ~/.codex/, but project scope lives under <root>/.weft/ with a
		// client-prefixed filename because weft does not own <root>/.codex/.
		{"codex", ScopeUser, filepath.Join(home, ".codex", ".weft-managed-index.json")},
		{"codex", ScopeProject, filepath.Join(root, ".weft", "codex-managed-index.json")},
	}

	for _, tc := range cases {
		t.Run(tc.client+"/"+string(tc.scope), func(t *testing.T) {
			ins, err := New(tc.client)
			if err != nil {
				t.Fatalf("New(%q): %v", tc.client, err)
			}
			asAsset, ok := ins.(AssetCapableInstaller)
			if !ok {
				t.Fatalf("%q does not implement AssetCapableInstaller", tc.client)
			}
			got, err := asAsset.ManagedIndexPath(AssetContext{Scope: tc.scope, ProjectRoot: root})
			if err != nil {
				t.Fatalf("ManagedIndexPath: %v", err)
			}
			if got != tc.want {
				t.Errorf("ManagedIndexPath(%s/%s) = %q, want %q", tc.client, tc.scope, got, tc.want)
			}
		})
	}
}

// TestManagedIndexPath_AllAssetInstallersCovered guards against a new adapter
// being added without a path assertion above.
func TestManagedIndexPath_AllAssetInstallersCovered(t *testing.T) {
	if got := len(AssetInstallers()); got != 6 {
		t.Fatalf("AssetInstallers() count = %d, want 6; update TestManagedIndexPath_PerClientPerScope for the new adapter", got)
	}
}

// TestHasManagedAssets covers the auto-sync predicate: false for an unconfigured
// client (no index), false for an index with zero entries (nothing to refresh),
// and true only once an index records at least one managed entry.
func TestHasManagedAssets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}
	ctx := AssetContext{Scope: ScopeUser}

	// (a) No index on disk → not configured.
	has, err := HasManagedAssets(ins, ctx)
	if err != nil {
		t.Fatalf("HasManagedAssets (no index): %v", err)
	}
	if has {
		t.Fatal("HasManagedAssets = true for a client with no index; auto-sync would expand into an unconfigured client")
	}

	indexPath := filepath.Join(home, ".claude", ".weft-managed-index.json")
	if err := os.MkdirAll(filepath.Dir(indexPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// (b) Index present but empty → still not configured (nothing to refresh).
	if err := writeManagedIndex(indexPath, &ManagedIndex{
		SchemaVersion: ManagedIndexSchemaVersion,
		Client:        "claude-code",
		Scope:         string(ScopeUser),
	}); err != nil {
		t.Fatalf("write empty index: %v", err)
	}
	has, err = HasManagedAssets(ins, ctx)
	if err != nil {
		t.Fatalf("HasManagedAssets (empty index): %v", err)
	}
	if has {
		t.Fatal("HasManagedAssets = true for an empty index; a fully-pruned client should not be re-onboarded")
	}

	// (c) Index with one entry → configured.
	if err := writeManagedIndex(indexPath, &ManagedIndex{
		SchemaVersion: ManagedIndexSchemaVersion,
		Client:        "claude-code",
		Scope:         string(ScopeUser),
		Entries: []IndexEntry{{
			Path:         filepath.Join(home, ".claude", "skills", "x", "SKILL.md"),
			AssetType:    AssetTypeSkill,
			SourcePlugin: "p",
			SourceID:     "x",
			ContentHash:  hashContent([]byte("body")),
		}},
	}); err != nil {
		t.Fatalf("write index with entry: %v", err)
	}
	has, err = HasManagedAssets(ins, ctx)
	if err != nil {
		t.Fatalf("HasManagedAssets (populated index): %v", err)
	}
	if !has {
		t.Fatal("HasManagedAssets = false for a client with a populated index; auto-sync would skip a client the user onboarded")
	}
}
