package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin/assets"
)

// TestPiWritesSkillToDocumentedRoots asserts the pi adapter writes an Agent
// Skill into pi's documented discovery roots for each scope — global
// `~/.pi/agent/skills/<id>/SKILL.md` and project `<root>/.pi/skills/...`.
//
// The path is the whole contract for a skills-only client: a skill written
// one directory away from where pi scans is installed and invisible, and
// nothing downstream reports an error. So the assertion reads the file off
// disk rather than inspecting the plan.
func TestPiWritesSkillToDocumentedRoots(t *testing.T) {
	for _, tc := range []struct {
		scope    Scope
		relative []string
	}{
		{ScopeUser, []string{".pi", "agent", "skills"}},
		{ScopeProject, []string{".pi", "skills"}},
	} {
		t.Run(string(tc.scope), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			root := t.TempDir()

			base := home
			if tc.scope == ScopeProject {
				base = root
			}

			ins := newPiInstaller()
			reader := newFakeReader(struct{ Plugin, Path, Content string }{
				Plugin: "p", Path: "skills/a.md",
				Content: "---\nname: a\ndescription: real description\n---\n# Body\n",
			})
			ctx := AssetContext{
				Scope:       tc.scope,
				ProjectRoot: root,
				WeftVersion: "v",
				Merged:      makeMerged([]assets.MergedSkill{skill("p", "a", "a", "a", "real description")}, nil),
			}
			plan, err := ins.PlanAssets(ctx, reader)
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			if len(plan.Writes) == 0 {
				t.Fatal("no writes planned")
			}
			if err := ins.ApplyAssets(plan); err != nil {
				t.Fatalf("apply: %v", err)
			}

			want := filepath.Join(append([]string{base}, append(tc.relative, "a", "SKILL.md")...)...)
			out, err := os.ReadFile(want)
			if err != nil {
				t.Fatalf("skill not at pi's discovery root %s: %v", want, err)
			}
			if !strings.Contains(string(out), "# Body") {
				t.Errorf("body missing from %s: %q", want, out)
			}
			if !strings.Contains(string(out), "<!-- weft-managed:") {
				t.Errorf("provenance comment missing from %s: %q", want, out)
			}
		})
	}
}

// TestPiProjectScopeRequiresRoot pins the error arm: without a project root
// there is no `.pi/skills` to resolve, and the adapter must say so rather
// than silently falling back to the user scope.
func TestPiProjectScopeRequiresRoot(t *testing.T) {
	ins := newPiInstaller()
	if _, err := ins.PlanAssets(AssetContext{Scope: ScopeProject}, nil); err == nil {
		t.Fatal("expected an error when project scope has no project root")
	}
	if _, err := ins.ManagedIndexPath(AssetContext{Scope: ScopeProject}); err == nil {
		t.Fatal("expected an error from ManagedIndexPath when project scope has no project root")
	}
}

// TestPiUninstallRemovesManagedSkills proves the uninstall path reaches the
// same roots the install path wrote to. Without this, a removal could report
// success while leaving the skills pi actually loads on disk.
func TestPiUninstallRemovesManagedSkills(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	ins := newPiInstaller()
	reader := newFakeReader(struct{ Plugin, Path, Content string }{
		Plugin: "p", Path: "skills/a.md",
		Content: "---\nname: a\ndescription: real description\n---\n# Body\n",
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
	if err := ins.ApplyAssets(plan); err != nil {
		t.Fatalf("apply: %v", err)
	}
	installed := filepath.Join(home, ".pi", "agent", "skills", "a", "SKILL.md")
	if _, err := os.Stat(installed); err != nil {
		t.Fatalf("precondition: skill not installed at %s: %v", installed, err)
	}

	uninstall, err := ins.PlanUninstall(ctx)
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	if err := ins.ApplyAssets(uninstall); err != nil {
		t.Fatalf("apply uninstall: %v", err)
	}
	if _, err := os.Stat(installed); !os.IsNotExist(err) {
		t.Errorf("managed skill still present at %s after uninstall (stat err = %v)", installed, err)
	}
}
