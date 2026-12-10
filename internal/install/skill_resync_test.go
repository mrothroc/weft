package install

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

func TestClaudeCodePlanRefreshesStaleManagedSkill(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	staleContent := "# A stale bundled skill\n"
	stalePath := claudeSkillFile(home, "a")
	if err := os.MkdirAll(filepath.Dir(stalePath), 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	if err := os.WriteFile(stalePath, []byte(staleContent), 0o644); err != nil {
		t.Fatalf("write stale skill: %v", err)
	}
	if err := writeManagedIndex(filepath.Join(home, ".claude", ".weft-managed-index.json"), &ManagedIndex{
		SchemaVersion: ManagedIndexSchemaVersion,
		WeftVersion:   "v-old",
		Client:        "claude-code",
		Scope:         string(ScopeUser),
		Entries: []IndexEntry{{
			Path:         stalePath,
			AssetType:    AssetTypeSkill,
			SourcePlugin: "p",
			SourceID:     "a",
			ContentHash:  hashContent([]byte(staleContent)),
		}},
	}); err != nil {
		t.Fatalf("write managed index: %v", err)
	}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin:  "p",
		Path:    "skills/a.md",
		Content: "---\nname: a\ndescription: fresh\n---\n# A fresh bundled skill\n",
	})
	plan, err := ins.PlanAssets(AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v-new",
		Merged: makeMerged([]assets.MergedSkill{
			skill("p", "a", "a", "a", "fresh"),
		}, nil),
	}, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Drift) != 0 {
		t.Fatalf("stale managed copy should not be treated as user drift: %+v", plan.Drift)
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("writes = %d, want 1; plan=%+v", len(plan.Writes), plan)
	}
	write := plan.Writes[0]
	if write.Path != stalePath {
		t.Fatalf("write path = %q, want %q", write.Path, stalePath)
	}
	if !write.IsUpdate {
		t.Fatalf("write.IsUpdate = false, want true for stale managed refresh")
	}
	if write.Entry.ContentHash == hashContent([]byte(staleContent)) {
		t.Fatalf("write kept stale content hash %s", write.Entry.ContentHash)
	}
}
