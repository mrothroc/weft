//go:build darwin || linux

package cli

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestB2StartupEnvironmentChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_B2_STARTUP_ENV") != "1" {
		return
	}
	b, err := consumeHeadlessStartup()
	if err != nil {
		t.Fatal(err)
	}
	defer b.finish()
	if err = b.ready(); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(b2ObservedStartup{os.Environ(), dir})
	if err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("WEFT_TEST_B2_STARTUP_OBSERVE")
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err = root.WriteFile(filepath.Base(path), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

var b2StartupKeys = []string{"HOME", "USERPROFILE", "WEFT_HOME", "WEFT_DB", "WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_PLUGIN_ENV_MODE", "WEFT_WORKER_CREDENTIAL", runtimepath.Env}

func TestB2StartupCaptureOnce(t *testing.T) {
	for _, key := range b2StartupKeys {
		t.Run(key, func(t *testing.T) {
			for _, state := range []string{"absent", "empty", "conflicting"} {
				t.Run(state, func(t *testing.T) {
					base := runtimepath.CaptureProcess()
					paths := fixtureInputs{base.Paths}.WithEnv(key, nil)
					if state != "absent" {
						value := ""
						if state == "conflicting" {
							value = "captured-value"
						}
						paths = fixtureEnvironment(paths, key, value)
					}
					paths = fixtureEnvironment(paths, "WEFT_TEST_B2_STARTUP_ENV", "1")
					observation := filepath.Join(t.TempDir(), "environment.json")
					paths = fixtureEnvironment(paths, "WEFT_TEST_B2_STARTUP_OBSERVE", observation)
					base.Paths = paths.Inputs
					saved := base.Clone()
					t.Setenv(key, "ambient-after-capture")
					exe, err := os.Executable()
					if err != nil {
						t.Fatal(err)
					}
					p, err := spawnOwnedHeadlessWorker(exe, []string{"-test.run=^TestB2StartupEnvironmentChild$"}, t.TempDir(), time.Now().Add(5*time.Second), base)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { b2RetireStartup(p) })
					got, gok := (runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: p.cmd.Env}}).LookupEnv(key)
					want, wok := base.LookupEnv(key)
					if gok != wok || got != want {
						t.Fatal("b2_startup_refused: launch recaptured ambient environment")
					}
					if !reflect.DeepEqual(base, saved) {
						t.Fatal("b2_startup_refused: caller snapshot mutated")
					}
					if err = p.awaitAndCommit(t.Context()); err != nil {
						t.Fatal(err)
					}
					if err = p.cmd.Wait(); err != nil {
						t.Fatal(err)
					}
					seen := b2StartupObservation(t, observation)
					actual, aok := (runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: seen.Environment}}).LookupEnv(key)
					if aok != wok || actual != want {
						t.Fatal("b2_startup_refused: actual child input differs")
					}
				})
			}
		})
	}
}

func TestB2StartupInputPair(t *testing.T) {
	before := os.Environ()
	base := runtimepath.CaptureProcess()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var launches [2]*headlessWorkerLaunch
	for i, label := range []string{"first", "second"} {
		input := base.Clone()
		input.Paths = fixtureEnvironment(fixtureInputs{input.Paths}, "WEFT_TEST_B2_STARTUP_ENV", "1").Inputs
		input.Paths = fixtureEnvironment(fixtureInputs{input.Paths}, "GO_WEFT_B1_PAIR", label).Inputs
		input.Paths = fixtureEnvironment(fixtureInputs{input.Paths}, "HOME", t.TempDir()).Inputs
		input.Paths = fixtureEnvironment(fixtureInputs{input.Paths}, "WEFT_TEST_B2_STARTUP_OBSERVE", filepath.Join(t.TempDir(), "environment.json")).Inputs
		dir := filepath.Join(t.TempDir(), label)
		if err = os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		p, e := spawnOwnedHeadlessWorker(exe, []string{"-test.run=^TestB2StartupEnvironmentChild$"}, dir, time.Now().Add(5*time.Second), input)
		if e != nil {
			t.Fatal(e)
		}
		launches[i] = p
		t.Cleanup(func() { b2RetireStartup(p) })
		got, _ := (runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: p.cmd.Env}}).LookupEnv("GO_WEFT_B1_PAIR")
		if got != label {
			t.Error("b2_startup_refused: independent launch snapshot lost")
		}
	}
	var wg sync.WaitGroup
	for _, p := range launches {
		wg.Go(func() {
			if err := p.awaitAndCommit(t.Context()); err != nil {
				t.Error(err)
				return
			}
			if err := p.cmd.Wait(); err != nil {
				t.Error(err)
				return
			}
			expected := runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: p.cmd.Env}}
			path, _ := expected.LookupEnv("WEFT_TEST_B2_STARTUP_OBSERVE")
			observed := b2StartupObservation(t, path)
			actual := runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: observed.Environment}}
			for _, key := range append(append([]string{}, b2StartupKeys...), "GO_WEFT_B1_PAIR") {
				got, gok := actual.LookupEnv(key)
				want, wok := expected.LookupEnv(key)
				if gok != wok || got != want {
					t.Error("b2_startup_refused: child environment differs from its snapshot")
				}
			}
			dir, err := filepath.EvalSymlinks(p.cmd.Dir)
			if err != nil || observed.Directory != dir {
				t.Error("b2_startup_refused: child cwd differs")
			}
		})
	}
	wg.Wait()
	if !reflect.DeepEqual(before, os.Environ()) {
		t.Fatal("b2_startup_refused: parent environment changed")
	}
}

type b2ObservedStartup struct {
	Environment []string
	Directory   string
}

func b2StartupObservation(t *testing.T, path string) b2ObservedStartup {
	t.Helper()
	var observed b2ObservedStartup
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	raw, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		t.Fatal("b2_startup_refused: child environment observation missing", err)
	}
	if err = json.Unmarshal(raw, &observed); err != nil {
		t.Fatal(err)
	}
	return observed
}
func b2RetireStartup(p *headlessWorkerLaunch) {
	if p.cmd.ProcessState == nil {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
	}
	_ = p.status.Close()
	_ = p.control.Close()
}

// Pin the sole production caller's existing snapshot plumbing. Runtime startup
// tests call the real launcher directly and cannot observe a reverted binding.
func TestB2StartupThreadContract(t *testing.T) {
	repo, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	checks := []struct {
		file, function string
		required       []string
		forbidden      []string
	}{
		{"internal/cli/runtime_inputs.go", "bind", []string{"return runWorkerStart(c, i.inputs)"}, []string{"runWorkerStart(c, i.inputs.Paths)", "runtimepath.CaptureProcess()"}},
		{"internal/cli/worker_start.go", "runWorkerStart", []string{"runHeadlessWorkerChild(cmd, headlessID, logPath, inputs.Paths)", "runWorkerStartForeground(cmd, inputs.Paths)"}, nil},
		{"internal/cli/worker_start.go", "runWorkerStartDetached", []string{"cwd := inputs.WorkingDir", "if inputs.WorkingDirErr != nil {", "spawnHeadlessWorker(exe, childArgs, cwd, deadline, inputs)"}, []string{"os.Getwd()", "runtimepath.Capture"}},
		{"internal/cli/worker_startup.go", "spawnOwnedHeadlessWorker", []string{"cmd.Env = inputs.Environ()"}, []string{"os.Environ()", "runtimepath.Capture"}},
	}
	for _, check := range checks {
		raw, err := root.ReadFile(check.file)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, check.file, raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		body := ""
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == check.function {
				body = string(raw[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
			}
		}
		if body == "" {
			t.Fatal("b2_thread_refused: production owner missing", check.function)
		}
		for _, text := range check.required {
			if strings.Count(body, text) != 1 {
				t.Error("b2_thread_refused: captured snapshot threading changed", check.function, text)
			}
		}
		for _, text := range check.forbidden {
			if strings.Contains(body, text) {
				t.Error("b2_thread_refused: production owner recaptured process", check.function)
			}
		}
		if check.function == "runWorkerStartDetached" {
			if strings.Index(body, "if inputs.WorkingDirErr != nil {") > strings.Index(body, "maintenance.PrepareHostStart") {
				t.Error("b2_thread_refused: working directory error moved past preparation")
			}
		}
	}
}
