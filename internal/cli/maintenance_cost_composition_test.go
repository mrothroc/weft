package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0CostCompositionChild(t *testing.T) {
	if os.Getenv("GO_M0_COST_COMPOSITION") != "1" {
		return
	}
	rootCmd.AddCommand(&cobra.Command{Use: "cohort-count", RunE: func(*cobra.Command, []string) error {
		layout, err := runtimepath.Current()
		if err != nil {
			return err
		}
		root, err := os.OpenRoot(layout.Root)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		data, err := root.ReadFile("maintenance/index.json")
		if err != nil {
			return err
		}
		var index struct{ Cohorts map[string]json.RawMessage }
		if err = json.Unmarshal(data, &index); err != nil {
			return err
		}
		if len(index.Cohorts) != 1 {
			return fmt.Errorf("bootstrap and command have %d durable cohorts, want 1", len(index.Cohorts))
		}
		return nil
	}})
	os.Args = []string{os.Args[0], "cohort-count"}
	Execute()
}

func TestM0CostBootstrapKeepsJoinedContext(t *testing.T) {
	root := t.TempDir()
	markProjectFixture(t, root)
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{"mode":"basic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), binary, "-test.run=^TestM0CostCompositionChild$")
	child.Dir = root
	child.Env = append(os.Environ(), "GO_M0_COST_COMPOSITION=1", runtimepath.Env+"="+runtimeenv.NewRuntimeRoot(t))
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("composition: %v\n%s", err, output)
	}
}
