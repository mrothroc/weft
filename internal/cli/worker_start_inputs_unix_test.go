//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// Serial: the existing registry seam stops startup immediately after enrollment.
// The real maintenance owner writes its root; no process cwd or env is changed.
func TestRunWorkerStartDetached_CapturedProjectRoot(t *testing.T) {
	ambient, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(project, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	inputs := runtimepath.CaptureProcess()
	inputs.WorkingDir, inputs.WorkingDirErr = nested, nil
	runtime, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, runtimepath.Env, runtime).Inputs
	if inputs.WorkingDir == ambient || project == findProjectRoot(runtimepath.CaptureProcess()) {
		t.Fatal("fixture must separate captured and ambient project roots")
	}
	layout, err := inputs.Paths.Layout()
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop after captured project enrollment")
	original := newRuntimeRegistry
	t.Cleanup(func() { newRuntimeRegistry = original })
	observed := false
	newRuntimeRegistry = func(runtimepath.Inputs) (*runtimeregistry.Registry, error) {
		observed = true
		owner, err := os.OpenRoot(layout.Root)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := owner.Close(); err != nil {
				t.Error(err)
			}
		}()
		raw, err := owner.ReadFile("maintenance/index.json")
		if err != nil {
			t.Fatal(err)
		}
		var index struct {
			Cohorts map[string]struct {
				Role      string
				Interests []struct{ Root string }
			}
		}
		if err := json.Unmarshal(raw, &index); err != nil {
			t.Fatal(err)
		}
		starters := 0
		for _, record := range index.Cohorts {
			if record.Role != "starter" {
				continue
			}
			starters++
			if len(record.Interests) != 1 || record.Interests[0].Root != project {
				t.Errorf("worker_root_refused: starter scope did not use captured project: got %+v, want %q", record.Interests, project)
			}
		}
		if starters != 1 {
			t.Errorf("worker_root_refused: want one observed starter, got %d", starters)
		}
		return nil, stop
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	if err := runWorkerStartDetached(cmd, inputs); !errors.Is(err, stop) {
		t.Fatalf("startup did not stop at registry observation: %v", err)
	}
	if !observed {
		t.Fatal("worker_root_refused: scope observation was not reached")
	}
	after, err := os.Getwd()
	if err != nil || after != ambient {
		t.Fatalf("parent cwd changed: %q %v", after, err)
	}
}
