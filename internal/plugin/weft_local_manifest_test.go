package plugin

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWeftLocalManifestPinsBundledSkills(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	manifestPath := filepath.Join(filepath.Dir(filename), "..", "..", "plugins", "weft-local", "plugin.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read real weft-local manifest: %v", err)
	}
	manifest, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("parse real weft-local manifest: %v", err)
	}
	if manifest.Bundle == nil {
		t.Fatal("real weft-local manifest has nil bundle")
	}
	if len(manifest.Bundle.Skills) != 2 {
		t.Fatalf("bundle skills = %d, want exactly 2", len(manifest.Bundle.Skills))
	}
	wantSkills := map[string]struct {
		installAs string
		path      string
	}{
		"weft-sdlc-workflow": {installAs: "weft-sdlc-workflow", path: "skills/sdlc.md"},
		"doc-currency":       {installAs: "doc-currency", path: "skills/doc-currency.md"},
	}
	for _, skill := range manifest.Bundle.Skills {
		want, ok := wantSkills[skill.ID]
		if !ok {
			t.Errorf("unexpected skill id %q", skill.ID)
			continue
		}
		if skill.InstallAs != want.installAs {
			t.Errorf("skill %q install_as = %q, want %q", skill.ID, skill.InstallAs, want.installAs)
		}
		if skill.Path != want.path {
			t.Errorf("skill %q path = %q, want %q", skill.ID, skill.Path, want.path)
		}
		if skill.ID == "doc-currency" {
			wantDescription := "Use when updating Markdown docs to reflect current code — sorts claims into generated / deleted / prose, then runs the doc-currency gate."
			if skill.Description != wantDescription {
				t.Errorf("doc-currency description = %q, want %q", skill.Description, wantDescription)
			}
		}
		delete(wantSkills, skill.ID)
	}
	for missing := range wantSkills {
		t.Errorf("missing bundled skill %q", missing)
	}
	if len(manifest.Bundle.Workflows) == 0 {
		t.Error("pre-existing bundle workflows were clobbered")
	}
	if len(manifest.Bundle.Docs) == 0 {
		t.Error("pre-existing bundle docs were clobbered")
	}
	if len(manifest.Bundle.Tools) == 0 {
		t.Error("pre-existing bundle tools were clobbered")
	}
	if len(manifest.Bundle.Gates) == 0 {
		t.Error("pre-existing bundle gates were clobbered")
	}
}

func TestWeftLocalConsumesLoginName(t *testing.T) {
	for _, path := range []string{"../../plugins/weft-local/plugin.yaml", "bundled/staged/weft-local/plugin.yaml"} {
		t.Run(path, func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			m, err := ParseManifest(data)
			if err != nil {
				t.Fatal(err)
			}
			checkLoginField(t, m, true)
		})
	}
}
