package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

// TestCursorWritesMDC asserts the cursor adapter emits a `.mdc` rule
// with the expected frontmatter shape.
func TestCursorWritesMDC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &cursorInstaller{}
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: should-be-ignored\ndescription: should-be-ignored\n---\n# Body\n",
	})
	ctx := AssetContext{
		Scope:       ScopeUser,
		WeftVersion: "v",
		Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "real description")}, nil),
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
	out, err := os.ReadFile(filepath.Join(home, ".cursor", "rules", "a.mdc"))
	if err != nil {
		t.Fatalf("read .mdc: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, "description: real description") {
		t.Errorf("frontmatter description missing: %q", got)
	}
	if !strings.Contains(got, "alwaysApply: false") {
		t.Errorf("alwaysApply field missing: %q", got)
	}
	if strings.Contains(got, "should-be-ignored") {
		t.Errorf("source frontmatter leaked into output: %q", got)
	}
	if !strings.Contains(got, "# Body") {
		t.Errorf("body missing: %q", got)
	}
	if !strings.Contains(got, "<!-- weft-managed:") {
		t.Errorf("provenance comment missing: %q", got)
	}
}

// TestCursorSlashCommandSkipped asserts slash commands produce a
// SkippedWarning, not a write.
func TestCursorSlashCommandSkipped(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &cursorInstaller{}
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
	if len(plan.Writes) != 0 {
		t.Errorf("writes = %d, want 0", len(plan.Writes))
	}
	if len(plan.Skipped) != 1 {
		t.Errorf("skipped = %d, want 1", len(plan.Skipped))
	}
}

// TestCursorRoundTripIdempotent: install → re-install yields zero writes.
func TestCursorRoundTripIdempotent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ins := &cursorInstaller{}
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
		t.Errorf("second plan should be empty, got writes=%d", len(plan2.Writes))
	}
}
