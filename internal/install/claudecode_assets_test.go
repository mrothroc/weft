package install

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

// fakeReader implements the readSourceFile signature used by the
// asset adapters. Stored as a per-(plugin, path) map so tests can
// supply distinct content for each skill.
type fakeReader struct {
	files map[string]string
}

func newFakeReader(entries ...struct{ Plugin, Path, Content string }) func(string, string) ([]byte, error) {
	r := &fakeReader{files: map[string]string{}}
	for _, e := range entries {
		r.files[e.Plugin+"|"+e.Path] = e.Content
	}
	return func(plugin, path string) ([]byte, error) {
		v, ok := r.files[plugin+"|"+path]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	}
}

// makeMerged is a tiny builder for MergedAssets used across adapter
// tests so the test bodies focus on the assertions.
func makeMerged(skills []assets.MergedSkill, cmds []assets.MergedSlashCommand) *assets.MergedAssets {
	return &assets.MergedAssets{Skills: skills, SlashCommands: cmds}
}

// Helper to make a MergedSkill with sane defaults.
func skill(plugin, id, requested, final, desc string) assets.MergedSkill {
	return assets.MergedSkill{
		SourcePlugin:         plugin,
		SourceID:             id,
		Path:                 "skills/" + id + ".md",
		RequestedInstallStem: requested,
		InstallFilename:      final,
		Title:                id,
		Description:          desc,
		Priority:             50,
	}
}

func slashCmd(plugin, id, command, desc string) assets.MergedSlashCommand {
	return assets.MergedSlashCommand{
		SourcePlugin: plugin,
		SourceID:     id,
		Command:      command,
		Path:         "commands/" + id + ".md",
		Description:  desc,
		Priority:     50,
	}
}

func claudeSkillFile(root, name string) string {
	return filepath.Join(root, ".claude", "skills", name, "SKILL.md")
}

// TestClaudeCodePlanWritesSkillFile asserts that PlanAssets +
// ApplyAssets writes a skill markdown into ~/.claude/skills/<stem>/SKILL.md
// with provenance and round-trips through the index cleanly.
func TestClaudeCodePlanWritesSkillFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v6.0.5-test",
		Merged: makeMerged([]assets.MergedSkill{
			skill("weft-platform", "custom-workflow", "custom-workflow", "custom-workflow", "Author a custom weft workflow."),
		}, nil),
	}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "weft-platform", Path: "skills/custom-workflow.md",
		Content: "---\nname: custom-workflow\ndescription: src desc\n---\n# Body\nhello\n",
	})
	ins := &claudeCodeInstaller{}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("writes = %d, want 1; plan=%+v", len(plan.Writes), plan)
	}
	wantPath := claudeSkillFile(home, "custom-workflow")
	if plan.Writes[0].Path != wantPath {
		t.Fatalf("write path = %q, want %q", plan.Writes[0].Path, wantPath)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	out, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	got := string(out)
	if !strings.HasPrefix(got, "---\n") {
		t.Errorf("missing frontmatter fence in output: %q", got)
	}
	if !strings.Contains(got, "<!-- weft-managed: source=weft-platform/custom-workflow stem=custom-workflow") {
		t.Errorf("missing provenance: %q", got)
	}
	if !strings.Contains(got, "# Body") {
		t.Errorf("body lost in output: %q", got)
	}
	// Index file written.
	idx, err := readManagedIndex(filepath.Join(home, ".claude", ".weft-managed-index.json"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if len(idx.Entries) != 1 || idx.Entries[0].SourceID != "custom-workflow" {
		t.Errorf("index = %+v, want 1 entry with id=custom-workflow", idx)
	}
	if idx.Entries[0].Path != wantPath {
		t.Errorf("index path = %q, want %q", idx.Entries[0].Path, wantPath)
	}
}

func TestDocCurrencySkillInstallsWithManifestActivationDescription(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const description = "Use when updating Markdown docs to reflect current code — sorts claims into generated / deleted / prose, then runs the doc-currency gate."
	merged := makeMerged([]assets.MergedSkill{
		skill("weft-local", "doc-currency", "doc-currency", "doc-currency", description),
	}, nil)
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "weft-local", Path: "skills/doc-currency.md", Content: "# Documentation currency\n",
	})
	installer := &claudeCodeInstaller{}
	plan, err := installer.PlanAssets(AssetContext{
		Scope: ScopeUser, WeftVersion: "test", Merged: merged,
	}, reader)
	if err != nil {
		t.Fatalf("PlanAssets: %v", err)
	}
	if err := installer.ApplyAssets(plan); err != nil {
		t.Fatalf("ApplyAssets: %v", err)
	}
	installed := claudeSkillFile(home, "doc-currency")
	data, err := os.ReadFile(installed)
	if err != nil {
		t.Fatalf("read installed SKILL.md: %v", err)
	}
	want := "description: " + description
	if !strings.Contains(string(data), want) {
		t.Fatalf("installed skill missing manifest-derived activation description %q:\n%s", want, data)
	}
}

// TestClaudeCodeMigratesManagedFlatSkillToDirectory simulates a v6.0.5
// managed flat skill and asserts a reinstall relocates it to the Agent
// Skills open-standard directory layout.
func TestClaudeCodeMigratesManagedFlatSkillToDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	oldPath := filepath.Join(home, ".claude", "skills", "a.md")
	oldBytes := []byte("---\nname: a\ndescription: old\n---\n<!-- weft-managed: source=p/a stem=a hash=sha256:old -->\n\n# A old\n")
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o755); err != nil {
		t.Fatalf("mkdir old skill dir: %v", err)
	}
	if err := os.WriteFile(oldPath, oldBytes, 0o644); err != nil {
		t.Fatalf("write old flat skill: %v", err)
	}
	idxPath := filepath.Join(home, ".claude", ".weft-managed-index.json")
	if err := writeManagedIndex(idxPath, &ManagedIndex{
		SchemaVersion: ManagedIndexSchemaVersion,
		WeftVersion:   "v6.0.5",
		Client:        "claude-code",
		Scope:         string(ScopeUser),
		Entries: []IndexEntry{{
			Path:         oldPath,
			AssetType:    AssetTypeSkill,
			SourcePlugin: "p",
			SourceID:     "a",
			ContentHash:  hashContent(oldBytes),
		}},
	}); err != nil {
		t.Fatalf("seed old index: %v", err)
	}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A new\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v6.3-test",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "new desc")}, nil),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("writes = %d, want 1; plan=%+v", len(plan.Writes), plan)
	}
	newPath := claudeSkillFile(home, "a")
	if plan.Writes[0].Path != newPath {
		t.Fatalf("write path = %q, want %q", plan.Writes[0].Path, newPath)
	}
	if len(plan.Removals) != 1 || plan.Removals[0].Path != oldPath {
		t.Fatalf("removals = %+v, want old flat path %s", plan.Removals, oldPath)
	}

	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old flat file should be removed, got err=%v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("new SKILL.md should exist: %v", err)
	}
	idx, err := readManagedIndex(idxPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if len(idx.Entries) != 1 || idx.Entries[0].Path != newPath {
		t.Fatalf("index entries = %+v, want only %s", idx.Entries, newPath)
	}
}

func TestClaudeCodeNormalizesSkillDescriptionFrontmatter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	s := skill("p", "a", "a", "a", "Use when planning\n  multi-agent work.")
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: source-name\ndescription: >-\n  folded source\n  description\n---\n# A\n",
	})
	plan, err := ins.PlanAssets(AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{s}, nil),
	}, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(plan.Writes))
	}
	got := string(plan.Writes[0].Bytes)
	if strings.Contains(got, "description: >-") {
		t.Fatalf("folded description should be normalized, got:\n%s", got)
	}
	if !strings.Contains(got, "name: a\n") {
		t.Fatalf("expected installed skill name to match final install stem, got:\n%s", got)
	}
	if !strings.Contains(got, "description: Use when planning multi-agent work.\n") {
		t.Fatalf("expected single-line normalized description, got:\n%s", got)
	}
	if strings.Contains(got, "source-name") {
		t.Fatalf("source frontmatter should not leak into installed skill, got:\n%s", got)
	}
}

func TestClaudeCodePreservesUnmanagedFlatSkillDuringDirectoryInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	userFlat := filepath.Join(home, ".claude", "skills", "a.md")
	if err := os.MkdirAll(filepath.Dir(userFlat), 0o755); err != nil {
		t.Fatalf("mkdir skills dir: %v", err)
	}
	if err := os.WriteFile(userFlat, []byte("# user-owned flat skill\n"), 0o644); err != nil {
		t.Fatalf("write user flat skill: %v", err)
	}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A managed\n",
	})
	plan, err := ins.PlanAssets(AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "desc")}, nil),
	}, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Removals) != 0 || len(plan.Drift) != 0 {
		t.Fatalf("unmanaged flat file should not be removed or flagged as drift; plan=%+v", plan)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got, err := os.ReadFile(userFlat); err != nil || string(got) != "# user-owned flat skill\n" {
		t.Fatalf("user flat file not preserved: got=%q err=%v", got, err)
	}
	if _, err := os.Stat(claudeSkillFile(home, "a")); err != nil {
		t.Fatalf("managed directory skill not written: %v", err)
	}
}

// TestClaudeCodeIdempotentReinstall asserts a re-install with the same
// inputs produces zero writes and zero removals.
func TestClaudeCodeIdempotentReinstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v6.0.5",
		Merged: makeMerged([]assets.MergedSkill{
			skill("p", "x", "x", "x", "desc"),
		}, nil),
	}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/x.md", Content: "# body\n",
	})
	ins := &claudeCodeInstaller{}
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
		t.Errorf("expected empty plan on re-install, got writes=%d removals=%d", len(plan2.Writes), len(plan2.Removals))
	}
}

// TestClaudeCodeAddPluginAddsFile verifies a delta-add path: install
// once with skill A, then install again with skills A+B.
func TestClaudeCodeAddPluginAddsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	reader := newFakeReader(
		struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/a.md", Content: "# A\n"},
		struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/b.md", Content: "# B\n"},
	)

	// First install: only A.
	ctx1 := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "ad")}, nil),
	}
	plan1, _ := ins.PlanAssets(ctx1, reader)
	if err := ins.ApplyAssets(plan1); err != nil {
		t.Fatal(err)
	}

	// Second: A+B.
	ctx2 := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged: makeMerged([]assets.MergedSkill{
			skill("p", "a", "a", "a", "ad"),
			skill("p", "b", "b", "b", "bd"),
		}, nil),
	}
	plan2, err := ins.PlanAssets(ctx2, reader)
	if err != nil {
		t.Fatalf("plan2: %v", err)
	}
	if len(plan2.Writes) != 1 {
		t.Errorf("writes = %d, want 1 (B added)", len(plan2.Writes))
	}
	if len(plan2.Removals) != 0 {
		t.Errorf("removals = %d, want 0", len(plan2.Removals))
	}
	_ = ins.ApplyAssets(plan2)
	if _, err := os.Stat(claudeSkillFile(home, "b")); err != nil {
		t.Errorf("expected b/SKILL.md after second install: %v", err)
	}
}

// TestClaudeCodeRemovePluginRemovesFile asserts that disabling a
// plugin (modeled here by dropping it from MergedAssets) results in
// REMOVE entries on the next install.
func TestClaudeCodeRemovePluginRemovesFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	reader := newFakeReader(
		struct{ Plugin, Path, Content string }{Plugin: "p", Path: "skills/a.md", Content: "# A\n"},
	)

	ctx1 := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "ad")}, nil),
	}
	plan1, _ := ins.PlanAssets(ctx1, reader)
	if err := ins.ApplyAssets(plan1); err != nil {
		t.Fatal(err)
	}

	// Now: empty plugin set.
	ctx2 := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged(nil, nil),
	}
	plan2, _ := ins.PlanAssets(ctx2, reader)
	if len(plan2.Removals) != 1 {
		t.Errorf("removals = %d, want 1", len(plan2.Removals))
	}
	_ = ins.ApplyAssets(plan2)
	if _, err := os.Stat(claudeSkillFile(home, "a")); !os.IsNotExist(err) {
		t.Errorf("a/SKILL.md should be gone, got err=%v", err)
	}
	// Index should be removed too because there are no managed entries left.
	if _, err := os.Stat(filepath.Join(home, ".claude", ".weft-managed-index.json")); !os.IsNotExist(err) {
		t.Errorf("index should be gone with empty entry list, got err=%v", err)
	}
}

// TestClaudeCodeUninstallPreservesUserAuthored asserts that we leave
// non-managed sibling files alone.
func TestClaudeCodeUninstallPreservesUserAuthored(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	// Install one managed skill.
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "ad")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}

	// Drop a user-authored sibling skill.
	userPath := filepath.Join(home, ".claude", "skills", "userfile.md")
	if err := os.WriteFile(userPath, []byte("---\nname: userfile\n---\n# user authored\n"), 0o600); err != nil {
		t.Fatalf("seed user file: %v", err)
	}

	// Uninstall.
	uPlan, err := ins.PlanUninstall(ctx)
	if err != nil {
		t.Fatalf("plan uninstall: %v", err)
	}
	if err := ins.ApplyAssets(uPlan); err != nil {
		t.Fatalf("apply uninstall: %v", err)
	}

	// Managed file gone, user file preserved.
	if _, err := os.Stat(claudeSkillFile(home, "a")); !os.IsNotExist(err) {
		t.Errorf("managed file should be gone")
	}
	if _, err := os.Stat(userPath); err != nil {
		t.Errorf("user file should still exist: %v", err)
	}
}

// TestClaudeCodeDriftDetection: install a skill, mutate the file,
// re-plan with a different desired hash, expect Drift not Write.
func TestClaudeCodeDriftDetection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A v1\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "ad")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}

	// User edits the managed file.
	managedPath := claudeSkillFile(home, "a")
	if err := os.WriteFile(managedPath, []byte("user edit\n"), 0o644); err != nil {
		t.Fatalf("user edit: %v", err)
	}

	// New input intends to update the file.
	reader2 := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A v2\n",
	})
	plan2, err := ins.PlanAssets(ctx, reader2)
	if err != nil {
		t.Fatalf("plan2: %v", err)
	}
	if len(plan2.Writes) != 0 {
		t.Errorf("writes = %d, want 0 (drift)", len(plan2.Writes))
	}
	if len(plan2.Drift) != 1 {
		t.Errorf("drift = %d, want 1", len(plan2.Drift))
	}
}

// TestClaudeCodeProvenanceParseable: written files contain a
// machine-parseable provenance comment.
func TestClaudeCodeProvenanceParseable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "ad")}, nil),
	}
	plan, _ := ins.PlanAssets(ctx, reader)
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(claudeSkillFile(home, "a"))
	if !strings.Contains(string(got), "<!-- weft-managed: source=p/a stem=a hash=sha256:") {
		t.Errorf("provenance comment missing: %q", got)
	}
}

// TestClaudeCodeSlashCommandWritten verifies the slash command path
// also writes a file under .claude/commands/.
func TestClaudeCodeSlashCommandWritten(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "commands/foo.md",
		Content: "# /foo body\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged(nil, []assets.MergedSlashCommand{slashCmd("p", "foo", "foo", "foo cmd")}),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Writes) != 1 {
		t.Fatalf("writes = %d, want 1; plan=%+v", len(plan.Writes), plan)
	}
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(home, ".claude", "commands", "foo.md"))
	if err != nil {
		t.Fatalf("expected slash command file: %v", err)
	}
	if !strings.Contains(string(out), "/foo body") {
		t.Errorf("body missing: %q", out)
	}
}

// TestClaudeCodeTargetClientFiltering asserts that a skill with
// target_clients={cursor} is not written by the claude-code adapter.
func TestClaudeCodeTargetClientFiltering(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &claudeCodeInstaller{}

	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md", Content: "# A\n",
	})
	s := skill("p", "a", "a", "a", "d")
	s.TargetClients = []string{"cursor"} // explicit: only cursor
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{s}, nil),
	}
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Writes) != 0 {
		t.Errorf("writes = %d, want 0 (filtered out)", len(plan.Writes))
	}
}

func TestClaudeAskHelper(t *testing.T) {
	for _, tc := range []string{"conflict", "noPython", "reinstall", "uninstall", "modified"} {
		t.Run(tc, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			root := filepath.Join(home, ".claude")
			helper := filepath.Join(root, "hooks", "weft-ask.py")
			settings := filepath.Join(root, "settings.json")
			conflict := `{"hooks":{"Stop":[{"hooks":[{"args":["` + filepath.ToSlash(filepath.Join(root, "hooks", "weft-stop.sh")) + `"]}]}]}}`
			if tc == "conflict" {
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(settings, []byte(conflict), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "noPython" {
				t.Setenv("PATH", t.TempDir())
			}
			ins := &claudeCodeInstaller{}
			ctx := AssetContext{Server: MCPServer{Command: "weft"}, Scope: ScopeUser, Merged: makeMerged(nil, nil)}
			install := func() *AssetPlan {
				t.Helper()
				plan, err := ins.PlanAssets(ctx, newFakeReader())
				if err != nil {
					t.Fatal(err)
				}
				if err := ins.ApplyAssets(plan); err != nil {
					t.Fatal(err)
				}
				return plan
			}
			plan := install()
			if tc == "noPython" {
				if _, err := os.Stat(helper); !os.IsNotExist(err) {
					t.Fatal("installed helper without Python")
				}
				for _, skip := range plan.Skipped {
					if skip.SourceID == "weft-ask" && strings.Contains(skip.Reason, "Python") {
						return
					}
				}
				t.Fatal("missing helper skip notice")
			}
			if _, err := os.Stat(helper); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(settings)
			if err != nil || (tc != "conflict" && strings.Count(string(raw), "weft-ask.py") != 1) {
				t.Fatalf("unexpected settings %s: %v", raw, err)
			}
			switch tc {
			case "conflict":
				if string(raw) != conflict || plan.stop.warning == nil {
					t.Fatal("Stop conflict not preserved")
				}
			case "reinstall":
				if again := install(); len(again.Writes)+len(again.Removals) != 0 || !again.stop.unchanged {
					t.Fatal("reinstall changed assets")
				}
			case "uninstall", "modified":
				if tc == "modified" {
					if err := os.WriteFile(helper, []byte("edited"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				removal, err := ins.PlanUninstall(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := ins.ApplyAssets(removal); err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(helper)
				if tc == "modified" {
					if err != nil || string(got) != "edited" {
						t.Fatal("lost modified helper")
					}
				} else if !os.IsNotExist(err) {
					t.Fatal("unchanged helper left behind")
				}
			}
		})
	}
}

func TestClaudeStopWatcher(t *testing.T) {
	for _, tc := range []string{"user", "project", "upgrade", "modified", "conflict", "unmanagedHelper"} {
		t.Run(tc, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			ins := &claudeCodeInstaller{}
			ctx := AssetContext{Server: MCPServer{Command: "/bin/weft"}, Scope: ScopeUser, Merged: makeMerged(nil, nil)}
			file := "settings.json"
			if tc == "project" {
				ctx.Scope = ScopeProject
				ctx.ProjectRoot = t.TempDir()
				home = ctx.ProjectRoot
				file = "settings.local.json"
			}
			root := filepath.Join(home, ".claude")
			settings := filepath.Join(root, file)
			helper := filepath.Join(root, "hooks", "weft-ask.py")
			py, err := exec.LookPath("python3")
			if err != nil {
				t.Fatal(err)
			}
			first := map[string]any{"type": "command", "command": "/bin/sh", "args": []string{filepath.Join(root, "hooks", "weft-stop.sh"), py, ctx.Server.Command}, "asyncRewake": true, "timeout": 6}
			second := map[string]any{"type": "command", "command": py, "args": []string{"-I", helper, "check", "--stop"}, "asyncRewake": true, "timeout": 43200}
			group := func(entries ...any) map[string]any { return map[string]any{"hooks": entries} }
			write := func(g any) {
				t.Helper()
				raw, err := json.Marshal(map[string]any{"hooks": map[string]any{"Stop": []any{g}}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(settings, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(groups ...any) {
				t.Helper()
				raw, err := os.ReadFile(settings)
				if err != nil {
					t.Fatal(err)
				}
				var doc struct{ Hooks struct{ Stop []any } }
				if json.Unmarshal(raw, &doc) != nil || len(doc.Hooks.Stop) != len(groups) || len(groups) > 0 && groupID(doc.Hooks.Stop) != groupID(groups) {
					t.Fatalf("unexpected Stop groups: %s", raw)
				}
			}
			plan := func() *AssetPlan {
				t.Helper()
				p, err := ins.PlanAssets(ctx, newFakeReader())
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			apply := func(p *AssetPlan) {
				t.Helper()
				if err := ins.ApplyAssets(p); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "upgrade" {
				p := plan()
				p.stop.group = group(first)
				for i, e := range p.NewIndex.Entries {
					if e.AssetType == "stop_hook" {
						p.NewIndex.Entries[i].StopGroupHash = groupID(p.stop.group)
					}
				}
				apply(p)
				check(group(first))
			}
			if tc == "unmanagedHelper" {
				if err := os.MkdirAll(filepath.Dir(helper), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(helper, []byte("local"), 0600); err != nil {
					t.Fatal(err)
				}
				apply(plan())
				if _, err := os.Stat(settings); !os.IsNotExist(err) {
					t.Fatal("registered a group with an unmanaged helper")
				}
				return
			}
			if tc == "conflict" {
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				write(group(second))
				apply(plan())
				check(group(second))
				if _, err := os.Stat(helper); err != nil {
					t.Fatal(err)
				}
				return
			}
			apply(plan())
			check(group(first, second))
			if tc == "modified" {
				second["timeout"] = 10
				write(group(first, second))
			}
			removal, err := ins.PlanUninstall(ctx)
			if err != nil {
				t.Fatal(err)
			}
			apply(removal)
			if tc == "modified" {
				check(group(first, second))
			} else {
				check()
			}
		})
	}
}
