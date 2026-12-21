package weftsdlc

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/install"
	"wefthq.dev/weft/internal/plugin/assets"
)

func TestAskAssets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	script, err := PluginFS.ReadFile("hooks/weft-ask.py")
	if err != nil {
		t.Fatal(err)
	}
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
		ctx := install.AssetContext{Scope: scope, ProjectRoot: t.TempDir(), Merged: merged, Server: install.MCPServer{Command: "weft"}}
		plan, err := client.(install.AssetCapableInstaller).PlanAssets(ctx,
			func(_, path string) ([]byte, error) { return PluginFS.ReadFile(path) })
		if err != nil {
			t.Fatal(err)
		}
		root := home
		if scope == install.ScopeProject {
			root = ctx.ProjectRoot
		}
		target := filepath.Join(root, ".claude", "hooks", "weft-ask.py")
		if err := client.(install.AssetCapableInstaller).ApplyAssets(plan); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, script) {
			t.Errorf("%s missing installed helper or wrong bytes: %v", scope, err)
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
}
