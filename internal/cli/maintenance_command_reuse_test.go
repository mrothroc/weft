package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0ReturnedCommandErrorFinishesLifetime(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	refused := errors.New("command refused")
	command := &cobra.Command{Use: "repeat", SilenceUsage: true, SilenceErrors: true}
	command.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error { return retainMaintenanceCommand(cmd, root) }
	command.PersistentPostRunE = closeApp
	for _, phase := range []string{"pre", "run", "post"} {
		t.Run(phase, func(t *testing.T) {
			command.PreRunE = func(*cobra.Command, []string) error {
				if phase == "pre" {
					return refused
				}
				return nil
			}
			command.RunE = func(*cobra.Command, []string) error {
				if phase == "run" {
					return refused
				}
				return nil
			}
			command.PostRunE = func(*cobra.Command, []string) error {
				if phase == "post" {
					return refused
				}
				return nil
			}
			command.SetArgs(nil)
			if err := command.Execute(); !errors.Is(err, refused) {
				t.Fatalf("refusal changed: %v", err)
			}
			assertNoCommandCohorts(t)
			command.PreRunE = nil
			command.PostRunE = nil
			command.RunE = func(*cobra.Command, []string) error { return nil }
			if err := command.Execute(); err != nil {
				t.Fatalf("second command: %v", err)
			}
			assertNoCommandCohorts(t)
		})
	}
}

func assertNoCommandCohorts(t *testing.T) {
	t.Helper()
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.OpenRoot(layout.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	data, err := directory.ReadFile("maintenance/index.json")
	if err != nil {
		t.Fatal(err)
	}
	var index struct{ Cohorts map[string]json.RawMessage }
	if err = json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Cohorts) != 0 {
		t.Fatalf("returned command retained %d unfinished cohorts", len(index.Cohorts))
	}
}

func TestM0SequentialExecuteChild(t *testing.T) {
	if !slices.Contains(os.Args, "--sequential-execute-child") {
		return
	}
	seen := map[string]bool{}
	command := &cobra.Command{Use: "repeat-cohort", RunE: func(*cobra.Command, []string) error {
		layout, err := runtimepath.Current()
		if err != nil {
			return err
		}
		directory, err := os.OpenRoot(layout.Root)
		if err != nil {
			return err
		}
		defer func() { _ = directory.Close() }()
		data, err := directory.ReadFile("maintenance/index.json")
		if err != nil {
			return err
		}
		var index struct{ Cohorts map[string]json.RawMessage }
		if err = json.Unmarshal(data, &index); err != nil {
			return err
		}
		if len(index.Cohorts) != 1 {
			return fmt.Errorf("command has %d cohorts, want 1", len(index.Cohorts))
		}
		for id := range index.Cohorts {
			if seen[id] {
				return fmt.Errorf("second command reused closed identity")
			}
			seen[id] = true
		}
		return nil
	}}
	rootCmd.AddCommand(command)
	for range 2 {
		os.Args = []string{os.Args[0], "repeat-cohort"}
		rootCmd.SetArgs([]string{"repeat-cohort"})
		Execute()
		assertNoCommandCohorts(t)
	}
	if len(seen) != 2 {
		t.Fatalf("created %d identities, want 2", len(seen))
	}
}

func TestM0SequentialExecuteKeepsSingleCurrentCohort(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), binary, "-test.run=^TestM0SequentialExecuteChild$", "--", "--sequential-execute-child")
	child.Dir = t.TempDir()
	markProjectFixture(t, child.Dir)
	if err := os.WriteFile(filepath.Join(child.Dir, ".weft", "config.json"), []byte(`{"mode":"basic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	child.Env = append(os.Environ(), runtimepath.Env+"="+runtimeenv.NewRuntimeRoot(t))
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("sequential commands: %v\n%s", err, output)
	}
}
