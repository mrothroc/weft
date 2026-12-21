package weftsdlc

import (
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/plugin/assets"
)

func TestAskAssets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	client, err := install.New("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	merged := &assets.MergedAssets{}
	for _, name := range operatorDecisionSkills {
		merged.Skills = append(merged.Skills, assets.MergedSkill{
			SourcePlugin: "weft-sdlc", SourceID: name,
			InstallFilename: name, Path: "skills/" + name + ".md",
		})
	}
	for _, scope := range []install.Scope{install.ScopeUser, install.ScopeProject} {
		ctx := install.AssetContext{Scope: scope, ProjectRoot: t.TempDir(), Merged: merged}
		plan, err := client.(install.AssetCapableInstaller).PlanAssets(ctx,
			func(_, path string) ([]byte, error) { return PluginFS.ReadFile(path) })
		if err != nil {
			t.Fatal(err)
		}
		// The companion installs hooks beside skills under the managed root.
		target := filepath.Join(filepath.Dir(plan.IndexPath), "hooks", "weft-ask.py")
		for _, w := range plan.Writes {
			if filepath.Base(w.Path) == "weft-ask.py" {
				target = w.Path
			}
		}
		count := 0
		for _, w := range plan.Writes {
			if w.Entry.AssetType != install.AssetTypeSkill {
				continue
			}
			count++
			rel, err := filepath.Rel(filepath.Dir(w.Path), target)
			if err != nil {
				t.Fatal(err)
			}
			want := `python3 -I "${CLAUDE_SKILL_DIR}/` + filepath.ToSlash(rel) + `"`
			if !strings.Contains(string(w.Bytes), want) {
				t.Errorf("%s %s missing %s", scope, w.Entry.SourceID, want)
			}
		}
		if count != len(operatorDecisionSkills) {
			t.Fatalf("%s planned %d skills", scope, count)
		}
	}
	if _, err := PluginFS.ReadFile("hooks/weft-ask.py"); err != nil {
		t.Error(err)
	}
}
