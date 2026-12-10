package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

func TestGeminiPlanWritesOpenStandardSkillDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := newGeminiInstaller()
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: old\ndescription: >-\n  old folded\n---\n# Body\n",
	})
	s := skill("p", "a", "a", "a", "Use when planning\nwork.")
	s.TargetClients = []string{"gemini"}
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{s}, nil),
	}

	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	wantPath := filepath.Join(home, ".gemini", "skills", "a", "SKILL.md")
	if len(plan.Writes) != 1 || plan.Writes[0].Path != wantPath {
		t.Fatalf("writes = %+v, want one write to %s", plan.Writes, wantPath)
	}
	if strings.Contains(string(plan.Writes[0].Bytes), "description: >-") {
		t.Fatalf("description should be single-line, got:\n%s", plan.Writes[0].Bytes)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	if !strings.Contains(string(got), "name: a\n") || !strings.Contains(string(got), "description: Use when planning work.\n") {
		t.Fatalf("frontmatter not normalized:\n%s", got)
	}
}

func TestOpenCodePlanWritesOpenStandardSkillDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := newOpenCodeInstaller()
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# Body\n",
	})
	s := skill("p", "a", "a", "a", "desc")
	s.TargetClients = []string{"opencode"}
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{s}, nil),
	}

	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	wantPath := filepath.Join(home, ".config", "opencode", "skills", "a", "SKILL.md")
	if len(plan.Writes) != 1 || plan.Writes[0].Path != wantPath {
		t.Fatalf("writes = %+v, want one write to %s", plan.Writes, wantPath)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected OpenCode SKILL.md: %v", err)
	}
}

func TestOpenStandardSkillDirectoryInstallIsIdempotent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := newGeminiInstaller()
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# Body\n",
	})
	s := skill("p", "a", "a", "a", "desc")
	s.TargetClients = []string{"gemini"}
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{s}, nil),
	}

	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan1: %v", err)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply1: %v", err)
	}
	plan2, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan2: %v", err)
	}
	if !plan2.IsEmpty() {
		t.Fatalf("reinstall should be idempotent, got writes=%d removals=%d drift=%d", len(plan2.Writes), len(plan2.Removals), len(plan2.Drift))
	}
}
