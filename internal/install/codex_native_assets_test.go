package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

// forceCodexNativeMode is a test helper that forces the codex
// adapter onto the native `.agents/skills/<stem>/SKILL.md` path by
// overriding the version probe to return a >= 0.94.0 string. Use at the
// top of any test that asserts native-path behavior; tests for the
// fallback marker-block path should call forceMarkerBlockMode instead.
func forceCodexNativeMode(t *testing.T) {
	t.Helper()
	resetCodexVersionCacheForTest()
	prev := codexVersionProbe
	codexVersionProbe = func() string { return "codex-cli 0.128.0" }
	t.Cleanup(func() {
		codexVersionProbe = prev
		resetCodexVersionCacheForTest()
	})
}

// TestCodexNative_PlanWritesSKILLMD: native mode + one skill targeting
// codex produces one AssetWrite landing at
// `~/.codex/.agents/skills/<stem>/SKILL.md` with codex frontmatter,
// provenance, and body.
func TestCodexNative_PlanWritesSKILLMD(t *testing.T) {
	forceCodexNativeMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "test",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(plan.Writes))
	}
	wantPath := filepath.Join(home, ".codex", ".agents", "skills", "a", "SKILL.md")
	if plan.Writes[0].Path != wantPath {
		t.Errorf("path = %q, want %q", plan.Writes[0].Path, wantPath)
	}
	if plan.Writes[0].Entry.AssetType != AssetTypeSkill {
		t.Errorf("asset_type = %q, want skill", plan.Writes[0].Entry.AssetType)
	}

	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	s := string(got)
	if !strings.HasPrefix(s, "---") {
		t.Errorf("expected YAML frontmatter at start: %q", s)
	}
	if !strings.Contains(s, "name: a") {
		t.Errorf("expected 'name: a' in frontmatter: %q", s)
	}
	if !strings.Contains(s, "description: ") {
		t.Errorf("expected description in frontmatter: %q", s)
	}
	if !strings.Contains(s, "Body of a") {
		t.Errorf("expected source body: %q", s)
	}
	if !strings.Contains(s, "<!-- weft-managed: source=") {
		t.Errorf("expected provenance comment: %q", s)
	}
	// AGENTS.md MUST NOT be touched in native mode (no marker block).
	if _, err := os.Stat(filepath.Join(home, ".codex", "AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("AGENTS.md should not be touched in native mode: %v", err)
	}
}

// TestCodexNative_Idempotent: native install + re-plan produces empty plan.
func TestCodexNative_Idempotent(t *testing.T) {
	forceCodexNativeMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "test",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	plan2, _ := ins.PlanAssets(ctx, reader)
	if !plan2.IsEmpty() {
		t.Errorf("expected idempotent plan, got writes=%d removals=%d drift=%d",
			len(plan2.Writes), len(plan2.Removals), len(plan2.Drift))
	}
}

// TestCodexNative_RemovesOrphans: a skill that's no longer in the
// active plugin set is graduated to AssetRemoval on the next install.
func TestCodexNative_RemovesOrphans(t *testing.T) {
	forceCodexNativeMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader1 := newFakeReader(
		struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/a.md", Content: "# A\n"},
		struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/b.md", Content: "# B\n"},
	)
	ctx1 := AssetContext{
		Scope: ScopeUser, WeftVersion: "v",
		Merged: makeMerged([]assets.MergedSkill{
			skill("p", "a", "a", "a", "aa"),
			skill("p", "b", "b", "b", "bb"),
		}, nil),
	}
	plan, _ := ins.PlanAssets(ctx1, reader1)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply 1: %v", err)
	}

	// Re-plan with skill "b" removed.
	ctx2 := AssetContext{
		Scope: ScopeUser, WeftVersion: "v",
		Merged: makeMerged([]assets.MergedSkill{
			skill("p", "a", "a", "a", "aa"),
		}, nil),
	}
	plan2, err := ins.PlanAssets(ctx2, reader1)
	if err != nil {
		t.Fatalf("plan 2: %v", err)
	}
	if len(plan2.Removals) != 1 {
		t.Fatalf("removals = %d, want 1", len(plan2.Removals))
	}
	if !strings.Contains(plan2.Removals[0].Path, filepath.Join("skills", "b", "SKILL.md")) {
		t.Errorf("expected removal of skills/b/SKILL.md, got %q", plan2.Removals[0].Path)
	}
}

// TestCodexFallback_VersionTooOld: when the probe reports a version
// older than 0.94.0, the marker-block path runs unchanged. This is the
// regression guarantee for the pre-native install behavior.
func TestCodexFallback_VersionTooOld(t *testing.T) {
	resetCodexVersionCacheForTest()
	prev := codexVersionProbe
	codexVersionProbe = func() string { return "codex-cli 0.93.0" }
	t.Cleanup(func() {
		codexVersionProbe = prev
		resetCodexVersionCacheForTest()
	})

	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "test",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	// Marker-block path: AGENTS.md exists with the marker block.
	got, err := os.ReadFile(filepath.Join(home, ".codex", "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	if !strings.Contains(string(got), codexBlockStart) {
		t.Errorf("expected marker-block fallback to write AGENTS.md, got %q", got)
	}
	// Native path: skills dir MUST NOT exist when version is too old.
	if _, err := os.Stat(filepath.Join(home, ".codex", ".agents", "skills")); !os.IsNotExist(err) {
		t.Errorf("native skills dir should not exist for version 0.93.0")
	}
}

// TestCodexMigration_MarkerToNative: prevIdx has an AssetTypeAgentsMDBlock
// entry from a prior marker-block install. Running with native support triggers
// migration: the marker block is stripped (preserving user content)
// and native dirs are populated.
func TestCodexMigration_MarkerToNative(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}

	// Stage 1: install in marker-block mode (simulates pre-native baseline).
	resetCodexVersionCacheForTest()
	prevProbe := codexVersionProbe
	codexVersionProbe = func() string { return "codex-cli 0.93.0" }
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("marker-block plan: %v", err)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("marker-block apply: %v", err)
	}

	// Drop user content above and below the marker block.
	agentsPath := filepath.Join(home, ".codex", "AGENTS.md")
	prev, _ := os.ReadFile(agentsPath)
	const userAbove = "# User notes\n\nKeep me.\n\n"
	const userBelow = "\n# Footer\n\nKeep me too.\n"
	wrapped := userAbove + string(prev) + userBelow
	if err := os.WriteFile(agentsPath, []byte(wrapped), 0o644); err != nil {
		t.Fatalf("user wrap AGENTS.md: %v", err)
	}

	// Stage 2: probe-cache reset + native version reported = migration.
	resetCodexVersionCacheForTest()
	codexVersionProbe = func() string { return "codex-cli 0.128.0" }
	t.Cleanup(func() {
		codexVersionProbe = prevProbe
		resetCodexVersionCacheForTest()
	})

	// Re-edit AGENTS.md to make sure the user content is detected by
	// the marker-block drift check (since user wrapped without changing
	// the inner block, the block hash still matches the index — good
	// for migration).
	plan2, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("native migration plan: %v", err)
	}
	// Migration must produce: 1 Removal (the marker block), 1 Write
	// (the new native SKILL.md).
	if len(plan2.Removals) != 1 {
		t.Fatalf("removals = %d, want 1 (marker-block drain)", len(plan2.Removals))
	}
	if plan2.Removals[0].Entry.AssetType != AssetTypeAgentsMDBlock {
		t.Errorf("expected AGENTS.md block removal, got %s", plan2.Removals[0].Entry.AssetType)
	}
	if len(plan2.Writes) != 1 {
		t.Fatalf("writes = %d, want 1 (native SKILL.md)", len(plan2.Writes))
	}
	if plan2.Writes[0].Entry.AssetType != AssetTypeSkill {
		t.Errorf("expected native skill write, got %s", plan2.Writes[0].Entry.AssetType)
	}

	if err := ins.ApplyAssets(plan2); err != nil {
		t.Fatalf("native migration apply: %v", err)
	}

	// Post-migration assertions.
	got, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read AGENTS.md after migration: %v", err)
	}
	gotS := string(got)
	if strings.Contains(gotS, codexBlockStart) || strings.Contains(gotS, codexBlockEnd) {
		t.Errorf("marker block should be drained, AGENTS.md = %q", gotS)
	}
	if !strings.Contains(gotS, "User notes") {
		t.Errorf("user content above the marker block lost: %q", gotS)
	}
	if !strings.Contains(gotS, "Footer") {
		t.Errorf("user content below the marker block lost: %q", gotS)
	}

	// Native skill file present.
	nativePath := filepath.Join(home, ".codex", ".agents", "skills", "a", "SKILL.md")
	nativeBytes, err := os.ReadFile(nativePath)
	if err != nil {
		t.Fatalf("read native SKILL.md: %v", err)
	}
	if !strings.Contains(string(nativeBytes), "Body of a") {
		t.Errorf("native SKILL.md missing source body: %q", nativeBytes)
	}

	// Idempotent re-run.
	plan3, _ := ins.PlanAssets(ctx, reader)
	if !plan3.IsEmpty() {
		t.Errorf("post-migration re-plan should be empty, got writes=%d removals=%d drift=%d",
			len(plan3.Writes), len(plan3.Removals), len(plan3.Drift))
	}
}

// TestCodexMigration_RefusedOnDriftedBlock: when the marker block has
// been edited by the user, migration is refused. plan.Drift records
// the marker block; no native writes are emitted; the index keeps
// tracking the marker block so the next run can re-evaluate.
func TestCodexMigration_RefusedOnDriftedBlock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}

	// Marker-block install.
	resetCodexVersionCacheForTest()
	prev := codexVersionProbe
	codexVersionProbe = func() string { return "codex-cli 0.93.0" }
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}

	// User edits the marker block contents.
	agentsPath := filepath.Join(home, ".codex", "AGENTS.md")
	cur, _ := os.ReadFile(agentsPath)
	mangled := strings.Replace(string(cur), "Body of a", "USER MANGLED BODY", 1)
	if mangled == string(cur) {
		t.Fatal("test setup: expected to find Body of a")
	}
	if err := os.WriteFile(agentsPath, []byte(mangled), 0o644); err != nil {
		t.Fatal(err)
	}

	// Switch to native mode; migration must refuse the drifted block.
	resetCodexVersionCacheForTest()
	codexVersionProbe = func() string { return "codex-cli 0.128.0" }
	t.Cleanup(func() {
		codexVersionProbe = prev
		resetCodexVersionCacheForTest()
	})

	plan2, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("native plan: %v", err)
	}
	if len(plan2.Drift) != 1 {
		t.Fatalf("drift = %d, want 1 (refused migration)", len(plan2.Drift))
	}
	if plan2.Drift[0].Entry.AssetType != AssetTypeAgentsMDBlock {
		t.Errorf("expected drift on AGENTS.md block, got %s", plan2.Drift[0].Entry.AssetType)
	}
	// Native dir should NOT be populated when migration refused.
	for _, w := range plan2.Writes {
		if w.Entry.AssetType == AssetTypeSkill {
			t.Errorf("native SKILL.md should not be written when migration refused: %s", w.Path)
		}
	}
	for _, r := range plan2.Removals {
		if r.Entry.AssetType == AssetTypeAgentsMDBlock {
			t.Errorf("marker block should not be removed when migration refused")
		}
	}
}

// TestCodexMigration_ForceCompletes: the same drifted-block scenario as
// above but with --force overriding; migration completes (block drained,
// native dirs populated). Exercises the force flag together with the
// migration path, mirroring the operator workflow when an AGENTS.md
// edit blocks an upgrade.
func TestCodexMigration_ForceCompletes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}

	resetCodexVersionCacheForTest()
	prev := codexVersionProbe
	codexVersionProbe = func() string { return "codex-cli 0.93.0" }
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}

	agentsPath := filepath.Join(home, ".codex", "AGENTS.md")
	cur, _ := os.ReadFile(agentsPath)
	mangled := strings.Replace(string(cur), "Body of a", "USER MANGLED BODY", 1)
	if err := os.WriteFile(agentsPath, []byte(mangled), 0o644); err != nil {
		t.Fatal(err)
	}

	resetCodexVersionCacheForTest()
	codexVersionProbe = func() string { return "codex-cli 0.128.0" }
	t.Cleanup(func() {
		codexVersionProbe = prev
		resetCodexVersionCacheForTest()
	})

	ctx.Force = true
	plan2, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("force native plan: %v", err)
	}
	if len(plan2.Drift) != 0 {
		t.Errorf("with --force, drift should be cleared; got %d", len(plan2.Drift))
	}
	if len(plan2.Removals) != 1 || plan2.Removals[0].Entry.AssetType != AssetTypeAgentsMDBlock {
		t.Errorf("expected marker-block removal under --force; got %+v", plan2.Removals)
	}
	if len(plan2.Writes) != 1 || plan2.Writes[0].Entry.AssetType != AssetTypeSkill {
		t.Errorf("expected native SKILL.md write under --force; got %+v", plan2.Writes)
	}
	if err := ins.ApplyAssets(plan2); err != nil {
		t.Fatalf("force migration apply: %v", err)
	}
}

// TestCodexNative_RemovesAllWhenNoSkillsTarget: when a re-run yields
// zero codex-targeting skills in native mode, every previously-managed
// SKILL.md is graduated to AssetRemoval. Mirrors
// TestCodexRemovesBlockWhenNoSkillsTarget for the marker-block path.
func TestCodexNative_RemovesAllWhenNoSkillsTarget(t *testing.T) {
	forceCodexNativeMode(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A\n",
	})
	ctx := AssetContext{
		Scope: ScopeUser, WeftVersion: "v",
		Merged: makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(home, ".codex", ".agents", "skills", "a", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Fatalf("skill not created: %v", err)
	}

	// Re-run with no skills targeting codex.
	ctx2 := AssetContext{
		Scope: ScopeUser, WeftVersion: "v",
		Merged: makeMerged(nil, nil),
	}
	plan2, _ := ins.PlanAssets(ctx2, reader)
	if len(plan2.Removals) != 1 {
		t.Fatalf("removals = %d, want 1", len(plan2.Removals))
	}
	if err := ins.ApplyAssets(plan2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(skillPath); !os.IsNotExist(err) {
		t.Errorf("skill should be removed: %v", err)
	}
	// Per-skill dir should be pruned.
	if _, err := os.Stat(filepath.Join(home, ".codex", ".agents", "skills", "a")); !os.IsNotExist(err) {
		t.Errorf("per-skill dir should be pruned: %v", err)
	}
}

// TestCodexNative_ProjectScope: native installs honor project scope by
// writing under <repo>/.agents/skills/. Mirrors the user-scope test.
func TestCodexNative_ProjectScope(t *testing.T) {
	forceCodexNativeMode(t)
	root := t.TempDir()
	ins := &codexInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: aa\n---\n# Body of a\n",
	})
	ctx := AssetContext{
		Scope:       ScopeProject,
		ProjectRoot: root,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "aa")}, nil),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	wantPath := filepath.Join(root, ".agents", "skills", "a", "SKILL.md")
	if _, err := os.Stat(wantPath); err != nil {
		t.Errorf("expected SKILL.md at %s: %v", wantPath, err)
	}
}
