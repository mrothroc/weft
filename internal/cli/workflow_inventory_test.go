package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestWorkflowShowInventory(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err = os.MkdirAll(filepath.Join(root, ".weft"), 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, reason string
		fail         bool
	}{
		{"invented_gate", "", true}, {"verification", "", false},
		{"invented_gate", `    allow_unresolved: "deployment provider"` + "\n", false},
		{"verification", `    allow_unresolved: "deployment provider"` + "\n", false},
	} {
		workflow := "process: {name: probe}\nstates:\n  - {name: collected}\n  - {name: checked, terminal: true, terminal_kind: success}\ninitial: collected\ntransitions:\n  - from: collected\n    to: [checked]\ngate_bindings:\n  - transition: {from: collected, to: checked}\n    gate: " + tc.name + "\n" + tc.reason + "gates:\n  " + tc.name + ": {}\n"
		if err = os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(workflow), 0644); err != nil {
			t.Fatal(err)
		}
		cmd := &cobra.Command{}
		var out, diagnostics strings.Builder
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostics)
		err = runWorkflowShow(cmd, nil)
		if (err != nil) != tc.fail {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.fail && (out.Len() != 0 || !strings.Contains(err.Error(), "weft-local")) {
			t.Fatalf("out=%s err=%v", out.String(), err)
		}
		if tc.name == "verification" && diagnostics.Len() != 0 {
			t.Fatalf("declared gate produced diagnostics: %s", diagnostics.String())
		}
		if tc.reason != "" && tc.name != "verification" && !strings.Contains(diagnostics.String(), "gate resolution was not verified") {
			t.Fatalf("missing warning: %s", diagnostics.String())
		}
	}
}
