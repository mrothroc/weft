package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestB2cInstallCaptureOnce(t *testing.T) {
	for _, state := range []string{"absent", "empty", "conflicting"} {
		t.Run(state, func(t *testing.T) {
			inputs := runtimepath.CaptureProcess()
			inputs.WorkingDir = t.TempDir()
			inputs.WorkingDirErr = nil
			home := t.TempDir()
			inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, b2cHomeKey(), home).Inputs
			if state != "conflicting" {
				paths := fixtureInputs{inputs.Paths}.WithEnv(b2cHomeKey(), nil)
				if state == "empty" {
					paths = fixtureEnvironment(paths, b2cHomeKey(), "")
				}
				inputs.Paths = paths.Inputs
				inputs.Paths.Home = ""
				inputs.Paths.HomeErr = errors.New("captured HOME unavailable")
			}
			installed := filepath.Join(home, ".weft", "plugins", "snapshot-probe")
			if err := os.MkdirAll(installed, 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv(b2cHomeKey(), t.TempDir())
			t.Chdir(t.TempDir())
			before := os.Environ()
			saved := inputs.Clone()
			got, err := resolvePluginInstallDir("snapshot-probe", false, inputs)
			if inputs.Paths.HomeErr != nil {
				if !errors.Is(err, inputs.Paths.HomeErr) {
					t.Fatal("b2c_install_refused: captured HOME error lost")
				}
			} else if err != nil || got != installed {
				t.Fatal("b2c_install_refused: ambient HOME recaptured")
			}
			if !reflect.DeepEqual(before, os.Environ()) || !reflect.DeepEqual(saved, inputs) {
				t.Fatal("b2c_install_refused: input or parent mutated")
			}
		})
	}
	t.Run("cwd", func(t *testing.T) {
		inputs := runtimepath.CaptureProcess()
		inputs.WorkingDir = t.TempDir()
		inputs.WorkingDirErr = nil
		inputs.Paths.HomeErr = errors.New("must not inspect HOME before project-only success")
		markProjectFixture(t, inputs.WorkingDir)
		installed := filepath.Join(inputs.WorkingDir, ".weft", "plugins", "project-probe")
		if err := os.MkdirAll(installed, 0755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(t.TempDir())
		got, err := resolvePluginInstallDir("project-probe", true, inputs)
		physical, pathErr := filepath.EvalSymlinks(installed)
		if err != nil || pathErr != nil || got != physical {
			t.Fatal("b2c_install_refused: captured working directory lost")
		}
	})
}

func TestB2cFakeCaptureOnce(t *testing.T) {
	for _, state := range []string{"absent", "empty", "conflicting"} {
		t.Run(state, func(t *testing.T) {
			inputs := runtimepath.CaptureProcess()
			paths := fixtureInputs{inputs.Paths}.WithEnv("WEFT_HOME", nil)
			value := ""
			if state != "absent" {
				if state == "conflicting" {
					value = t.TempDir()
				}
				paths = fixtureEnvironment(paths, "WEFT_HOME", value)
			}
			inputs.Paths = paths.Inputs
			saved := inputs.Clone()
			t.Setenv("WEFT_HOME", t.TempDir())
			before := os.Environ()
			_, mp, _ := characterizationCLIPlugin(t, t.TempDir(), "cloud", inputs)
			if mp.Discovered.Dir != filepath.Join(value, "plugins", "daemon-owner") {
				t.Fatal("b2c_fake_refused: descriptor recaptured ambient WEFT_HOME")
			}
			if !reflect.DeepEqual(saved, inputs) || !reflect.DeepEqual(before, os.Environ()) {
				t.Fatal("b2c_fake_refused: input or parent mutated")
			}
		})
	}
}

func TestB2cIndependentInputs(t *testing.T) {
	before := os.Environ()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var inputs [2]runtimepath.ProcessInputs
	var roots [2]string
	for i := range inputs {
		inputs[i] = runtimepath.CaptureProcess()
		home := t.TempDir()
		roots[i] = t.TempDir()
		inputs[i].Paths = fixtureEnvironment(fixtureInputs{inputs[i].Paths}, b2cHomeKey(), home).Inputs
		inputs[i].Paths = fixtureEnvironment(fixtureInputs{inputs[i].Paths}, "WEFT_HOME", home).Inputs
		inputs[i].WorkingDir = roots[i]
		inputs[i].WorkingDirErr = nil
		if err := os.MkdirAll(filepath.Join(home, ".weft", "plugins", "pair-probe"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Go(func() {
			want := filepath.Join(inputs[i].Paths.Home, ".weft", "plugins", "pair-probe")
			got, err := resolvePluginInstallDir("pair-probe", false, inputs[i])
			if err != nil || got != want {
				t.Error("b2c_pair_refused: install crossed independent input")
			}
			pm, mp, tr := characterizationCLIPlugin(t, roots[i], "cloud", inputs[i])
			if mp.Discovered.Dir != filepath.Join(inputs[i].Paths.Home, "plugins", "daemon-owner") {
				t.Error("b2c_pair_refused: fake descriptor crossed independent input")
			}
			invoke, err := newTaskWatchDaemonInvokeFor(fakeTaskWatchHost{router: plugin.NewComponentRouter(pm)})
			if err != nil {
				t.Error(err)
				return
			}
			for _, method := range []string{"status", "event_poll"} {
				if _, err := invoke(context.Background(), method, nil); err != nil {
					t.Error(err)
				}
			}
			if len(tr.captured) != 2 {
				t.Error("b2c_pair_refused: fake transport route lost")
			}
		})
	}
	wg.Wait()
	after, err := os.Getwd()
	if err != nil || after != cwd || !reflect.DeepEqual(before, os.Environ()) {
		t.Fatal("b2c_pair_refused: process environment or cwd changed")
	}
}

func b2cHomeKey() string {
	if runtime.GOOS == "windows" {
		return "USERPROFILE"
	}
	return "HOME"
}

func TestB2cRelativeProjectLookup(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	inputs.WorkingDir = t.TempDir()
	inputs.WorkingDirErr = nil
	home := t.TempDir()
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, b2cHomeKey(), home).Inputs
	expected := filepath.Join(home, ".weft", "plugins", "relative-probe")
	if err := os.MkdirAll(expected, 0755); err != nil {
		t.Fatal(err)
	}
	ambient := t.TempDir()
	markProjectFixture(t, ambient)
	if err := os.MkdirAll(filepath.Join(ambient, ".weft", "plugins", "relative-probe"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ambient)
	got, err := resolvePluginInstallDir("relative-probe", false, inputs)
	if err != nil || got != expected {
		t.Fatal("b2c_install_refused: relative project lookup used ambient cwd")
	}
	// A captured Getwd failure cannot authorize the ambient project.
	inputs.WorkingDir = ambient // Existing marker makes a dropped error observably different.
	inputs.WorkingDirErr = errors.New("captured cwd unavailable")
	if findProjectRoot(inputs) != "" {
		t.Fatal("b2c_install_refused: cwd error fallback changed")
	}
}

// Runtime resolver tests cannot observe a reverted production command binding.
// Use the existing source-call guard without changing any of its assertions.
func TestB2cInvocationInputs(t *testing.T) {
	assertEntryInputCall(t, "internal/cli/runtime_inputs.go", "bind", "runPluginReload", "i.inputs")
	assertEntryInputCall(t, "internal/cli/plugin_reload.go", "runPluginReload", "resolvePluginInstallDir", "inputs")
	assertEntryInputCall(t, "internal/cli/plugin_reload.go", "resolvePluginInstallDir", "projectFor", "inputs")
}

// Serial: the real Cobra tree, stdout, and capture-time HOME/cwd are shared.
func TestB2cPluginReloadExecute(t *testing.T) {
	home := t.TempDir()
	t.Setenv(b2cHomeKey(), home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(home, "runtime"))
	t.Chdir(t.TempDir())
	const name = "reload-binding-probe"
	installed := filepath.Join(home, ".weft", "plugins", name)
	if err := os.MkdirAll(installed, 0755); err != nil {
		t.Fatal(err)
	}
	command, _, err := rootCmd.Find([]string{"plugin", "reload"})
	if err != nil {
		t.Fatal(err)
	}
	project := command.Flags().Lookup("project")
	oldProject, oldChanged := project.Value.String(), project.Changed
	if err := project.Value.Set("false"); err != nil {
		t.Fatal(err)
	}
	project.Changed = false
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		if err := project.Value.Set(oldProject); err != nil {
			t.Error(err)
		}
		project.Changed = oldChanged
	})
	rootCmd.SetArgs([]string{"plugin", "reload", name})
	var runErr error
	// Reuse the same newInvocation/bind + root Execute helper as other CLI tests.
	out := captureStdout(t, func() { runErr = executeFixtureRoot(t) })
	if runErr != nil {
		t.Fatalf("plugin reload Execute failed: %v", runErr)
	}
	if want := "Plugin \"" + name + "\" installed at " + installed; !strings.Contains(out, want) {
		t.Fatalf("plugin reload output missing %q: %s", want, out)
	}
}
