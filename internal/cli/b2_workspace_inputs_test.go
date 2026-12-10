//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
)

func TestB2RuntimeCaptureOnce(t *testing.T) {
	for _, key := range []string{"HOME", runtimepath.Env} {
		t.Run(key, func(t *testing.T) {
			for _, state := range []string{"absent", "empty", "conflicting"} {
				t.Run(state, func(t *testing.T) {
					inputs := captureFixtureInputs()
					inputs = fixtureEnvironment(inputs, "HOME", b2PrivateDirectory(t))
					inputs = fixtureEnvironment(inputs, runtimepath.Env, "")
					inputs = inputs.WithEnv(key, nil)
					if state != "absent" {
						value := ""
						if state == "conflicting" {
							value = b2PrivateDirectory(t)
						}
						inputs = fixtureEnvironment(inputs, key, value)
					}
					if key == "HOME" && state != "conflicting" {
						inputs.Home = ""
						inputs.HomeErr = errors.New("captured HOME unavailable")
					}
					want, werr := inputs.Layout()
					t.Setenv(key, b2PrivateDirectory(t))
					got, err := runtimeregistry.NewWithInputs(inputs.Inputs)
					if werr != nil {
						if err == nil || !errors.Is(err, inputs.HomeErr) {
							t.Fatal("b2_runtime_refused: captured HOME error lost")
						}
						return
					}
					if err != nil || got.RuntimeRoot() != want.Root || got.BaseDir() != want.Workers() {
						t.Fatal("b2_runtime_refused: registry recaptured ambient paths")
					}
				})
			}
		})
	}
}

func TestB2BindingsInputPair(t *testing.T) {
	before := os.Environ()
	var inputs [2]fixtureInputs
	for i := range inputs {
		inputs[i] = fixtureEnvironment(captureFixtureInputs(), "HOME", b2PrivateDirectory(t))
	}
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Go(func() {
			home := inputs[i].Home
			value := &workspaceBindings{Bindings: []workspaceBinding{{Name: home, Path: filepath.Join(home, "project")}}}
			if err := saveBindings(value, inputs[i].Inputs); err != nil {
				t.Error(err)
				return
			}
			got, err := loadBindings(inputs[i].Inputs)
			if err != nil || !reflect.DeepEqual(got, value) {
				t.Error("b2_bindings_refused: independent HOME crossed")
			}
			path, err := bindingsFilePath(inputs[i].Inputs)
			if err != nil || path != filepath.Join(home, ".weft", "workspace-bindings.json") {
				t.Error("b2_bindings_refused: path recaptured ambient HOME")
			}
		})
	}
	wg.Wait()
	if !reflect.DeepEqual(before, os.Environ()) {
		t.Fatal("b2_bindings_refused: parent environment changed")
	}
}

func TestB2ProvisionerInputPair(t *testing.T) {
	before := os.Environ()
	root := committedRuntimeSource(t)
	var inputs [2]runtimepath.ProcessInputs
	for i := range inputs {
		inputs[i] = runtimepath.CaptureProcess()
		inputs[i].Paths = fixtureEnvironment(fixtureInputs{inputs[i].Paths}, "HOME", b2PrivateDirectory(t)).Inputs
		inputs[i].Paths = fixtureEnvironment(fixtureInputs{inputs[i].Paths}, runtimepath.Env, b2PrivateDirectory(t)).Inputs
	}
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Go(func() {
			expected, err := inputs[i].Paths.Layout()
			if err != nil {
				t.Error(err)
				return
			}
			p, err := provisionerForShape(workerlabels.ShapePersistentProject, root, inputs[i])
			if err != nil {
				t.Error(err)
				return
			}
			lease := executor.LeaseRef{Token: inputs[i].Paths.Home, Generation: "1"}
			scoped, err := p.(executor.LeaseWorkspaceProvisioner).ScopeManagedLease(lease, time.Second, time.Now())
			if err != nil {
				t.Error(err)
				return
			}
			ws, err := scoped.Provision(t.Context(), executor.ProvisionOpts{RunID: "pair", TaskID: "pair", Lease: lease})
			if err != nil {
				t.Error(err)
				return
			}
			defer func() {
				if err := scoped.Cleanup(context.Background(), ws); err != nil {
					t.Error(err)
				}
			}()
			rel, err := filepath.Rel(expected.Workspaces(), ws.RootDir)
			if err != nil || !filepath.IsLocal(rel) || rel == "." {
				t.Error("b2_provisioner_refused: workspace escaped supplied runtime")
			}
		})
	}
	wg.Wait()
	if !reflect.DeepEqual(before, os.Environ()) {
		t.Fatal("b2_provisioner_refused: parent environment changed")
	}
}

func b2PrivateDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestB2BindingsCaptureOnce(t *testing.T) {
	for _, state := range []string{"absent", "empty", "conflicting"} {
		t.Run(state, func(t *testing.T) {
			inputs := captureFixtureInputs()
			if state == "conflicting" {
				inputs = fixtureEnvironment(inputs, "HOME", b2PrivateDirectory(t))
			} else {
				inputs = inputs.WithEnv("HOME", nil)
				if state == "empty" {
					inputs = fixtureEnvironment(inputs, "HOME", "")
				}
				inputs.Home = ""
				inputs.HomeErr = errors.New("captured HOME unavailable")
			}
			saved := inputs.Environ()
			t.Setenv("HOME", b2PrivateDirectory(t))
			path, err := bindingsFilePath(inputs.Inputs)
			if inputs.HomeErr != nil {
				if !errors.Is(err, inputs.HomeErr) {
					t.Fatal("b2_bindings_refused: captured HOME error lost")
				}
			} else if err != nil || path != filepath.Join(inputs.Home, ".weft", "workspace-bindings.json") {
				t.Fatal("b2_bindings_refused: ambient HOME recaptured")
			}
			if !reflect.DeepEqual(inputs.Environ(), saved) {
				t.Fatal("b2_bindings_refused: caller snapshot mutated")
			}
		})
	}
}
