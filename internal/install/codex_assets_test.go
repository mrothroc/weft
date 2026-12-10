package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

// forceMarkerBlockMode is the test helper that forces the codex
// adapter onto the marker-block path by overriding the version
// probe to return empty (probe failure -> supported=false). Use at the
// top of any test that asserts marker-block-specific behavior. Tests
// for the new native path should call forceCodexNativeMode instead.
func forceMarkerBlockMode(t *testing.T) {
	t.Helper()
	resetCodexVersionCacheForTest()
	prev := codexVersionProbe
	codexVersionProbe = func() string { return "" }
	t.Cleanup(func() {
		codexVersionProbe = prev
		resetCodexVersionCacheForTest()
	})
}

// TestCodexAppendsBlockToFreshAgentsFile asserts the marker block is
// appended to a previously-absent AGENTS.md.
func TestCodexAppendsBlockToFreshAgentsFile(t *testing.T) {
	forceMarkerBlockMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v6.0.5-test",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(plan.Writes))
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(home, ".codex", "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	s := string(got)
	if !strings.Contains(s, codexBlockStart) || !strings.Contains(s, codexBlockEnd) {
		t.Errorf("expected markers in output: %q", s)
	}
	if !strings.Contains(s, "## p/a") {
		t.Errorf("expected section heading for skill: %q", s)
	}
	if !strings.Contains(s, "Body of a") {
		t.Errorf("expected skill body in output: %q", s)
	}
}

// TestCodexPreservesUserContent: AGENTS.md has user content above and
// below the block; both halves survive across install/uninstall.
func TestCodexPreservesUserContent(t *testing.T) {
	forceMarkerBlockMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const userAbove = "# My personal AGENTS notes\n\nDo not lose this.\n\n"
	const userBelow = "\n# Footnote\n\nKeep me too.\n"
	agentsPath := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte(userAbove+userBelow), 0o644); err != nil {
		t.Fatal(err)
	}

	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A body\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "d")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(agentsPath)
	gotS := string(got)
	if !strings.Contains(gotS, "personal AGENTS notes") {
		t.Errorf("user content above block lost: %q", gotS)
	}
	if !strings.Contains(gotS, "Footnote") {
		t.Errorf("user content below block lost: %q", gotS)
	}
	if !strings.Contains(gotS, codexBlockStart) {
		t.Errorf("block missing: %q", gotS)
	}

	// Uninstall.
	uPlan, err := ins.PlanUninstall(ctx)
	if err != nil {
		t.Fatalf("plan uninstall: %v", err)
	}
	if err := ins.ApplyAssets(uPlan); err != nil {
		t.Fatal(err)
	}
	got2, _ := os.ReadFile(agentsPath)
	gotS2 := string(got2)
	if strings.Contains(gotS2, codexBlockStart) {
		t.Errorf("block should be gone: %q", gotS2)
	}
	if !strings.Contains(gotS2, "personal AGENTS notes") {
		t.Errorf("user content above lost on uninstall: %q", gotS2)
	}
	if !strings.Contains(gotS2, "Footnote") {
		t.Errorf("user content below lost on uninstall: %q", gotS2)
	}
}

// TestCodexIdempotentReinstall asserts re-running install with the
// same skills produces zero writes.
func TestCodexIdempotentReinstall(t *testing.T) {
	forceMarkerBlockMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "d")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}
	plan2, _ := ins.PlanAssets(ctx, reader)
	if !plan2.IsEmpty() {
		t.Errorf("expected idempotent plan, got writes=%d removals=%d", len(plan2.Writes), len(plan2.Removals))
	}
}

// TestCodexSlashCommandsSkipped asserts every slash command produces
// a SkippedWarning rather than a write or a block entry.
func TestCodexSlashCommandsSkipped(t *testing.T) {
	forceMarkerBlockMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "commands/foo.md", Content: "# foo\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged(nil, []assets.MergedSlashCommand{slashCmd("p", "foo", "foo", "f")}),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Writes) != 0 || len(plan.Removals) != 0 {
		t.Errorf("expected no writes/removals: %+v", plan)
	}
	if len(plan.Skipped) != 1 {
		t.Errorf("expected 1 skipped, got %d", len(plan.Skipped))
	}
}

// TestCodexBlockReplacedNotDuplicated: a second install with a
// different skill body should REPLACE the block, not append a second
// one.
func TestCodexBlockReplacedNotDuplicated(t *testing.T) {
	forceMarkerBlockMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}

	r1 := newFakeReader(struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/a.md", Content: "# v1\n"})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "d")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, r1)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}

	r2 := newFakeReader(struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/a.md", Content: "# v2\n"})
	plan2, _ := ins.PlanAssets(ctx, r2)
	if err := ins.ApplyAssets(plan2); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(home, ".codex", "AGENTS.md"))
	gotS := string(got)
	// Only one start sentinel.
	if strings.Count(gotS, codexBlockStart) != 1 {
		t.Errorf("expected single block, got: %q", gotS)
	}
	// New content present, old absent.
	if !strings.Contains(gotS, "v2") {
		t.Errorf("v2 missing from updated block: %q", gotS)
	}
	if strings.Contains(gotS, "v1") {
		t.Errorf("v1 still present after replace: %q", gotS)
	}
}

// TestCodexRemovesWhenNoSkillsTarget: when a re-run yields zero
// codex-targeting skills, the existing block must be stripped.
func TestCodexRemovesBlockWhenNoSkillsTarget(t *testing.T) {
	forceMarkerBlockMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/a.md", Content: "# A\n"})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "d")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}

	// Re-run with no skills.
	ctx2 := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged(nil, nil),
	}
	plan2, _ := ins.PlanAssets(ctx2, reader)
	if len(plan2.Removals) != 1 {
		t.Errorf("expected 1 removal (block strip), got %+v", plan2.Removals)
	}
	if err := ins.ApplyAssets(plan2); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(home, ".codex", "AGENTS.md"))
	if strings.Contains(string(got), codexBlockStart) {
		t.Errorf("block should be stripped, got: %q", got)
	}
}

// TestExtractCodexBlock unit test on the extract helper.
func TestExtractCodexBlock(t *testing.T) {
	in := []byte("intro\n" + codexBlockStart + "\nbody line 1\nbody line 2\n" + codexBlockEnd + "\nafter\n")
	body, ok := extractCodexBlock(in)
	if !ok {
		t.Fatal("expected block found")
	}
	if body != "body line 1\nbody line 2" {
		t.Errorf("body = %q", body)
	}

	// No block.
	if _, ok := extractCodexBlock([]byte("no markers here")); ok {
		t.Error("expected no block")
	}
}

// TestSpliceCodexBlockAppendOnEmpty ensures a fresh empty file gets a
// well-formed block.
func TestSpliceCodexBlockAppendOnEmpty(t *testing.T) {
	got := spliceCodexBlock(nil, "hello body")
	if !strings.HasPrefix(string(got), codexBlockStart+"\n") {
		t.Errorf("expected block to lead empty file, got: %q", got)
	}
	if !strings.Contains(string(got), "hello body") {
		t.Errorf("body missing: %q", got)
	}
}

// TestSpliceCodexBlockReplaceInner asserts the replace path keeps
// surrounding content untouched and only swaps inner bytes.
func TestSpliceCodexBlockReplaceInner(t *testing.T) {
	prev := "above\n" + codexBlockStart + "\nold\n" + codexBlockEnd + "\nbelow\n"
	got := spliceCodexBlock([]byte(prev), "new")
	if !strings.Contains(string(got), "above") || !strings.Contains(string(got), "below") {
		t.Errorf("surrounding content lost: %q", got)
	}
	if strings.Contains(string(got), "old") {
		t.Errorf("old content should be replaced: %q", got)
	}
	if !strings.Contains(string(got), "new") {
		t.Errorf("new content missing: %q", got)
	}
}
