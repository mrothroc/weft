package builtins

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/claude"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/opencode"
	"wefthq.dev/weft/internal/executor/pi"
)

// builtinConfigs is the canonical built-in engine config set used by the
// parity tests, mirroring what both surfaces load (the app's hardcoded
// defaults and a typical daemon.yaml).
func builtinConfigs() []executor.ExecutorConfig {
	return DefaultExecutorConfigs()
}

func TestDefaultEngineNames(t *testing.T) {
	want := []string{"claude", "codex", "opencode", "pi"}
	if got := DefaultEngineNames(); !slices.Equal(got, want) {
		t.Fatalf("DefaultEngineNames = %v, want %v", got, want)
	}
}

func loadedNames(t *testing.T, r *executor.ExecutorRegistry) []string {
	t.Helper()
	names := r.RegisteredNames()
	sort.Strings(names)
	return names
}

// stubLookPath resolves every binary to a stub path.
func stubLookPath(file string) (string, error) {
	return "/stub/" + file, nil
}

// missingLookPath simulates no engine binaries on PATH.
func missingLookPath(file string) (string, error) {
	return "", fmt.Errorf("%s: executable file not found in $PATH", file)
}

// TestRegister_SurfaceParity_Resolution is the A5 acceptance test: both the
// in-process (internal/app) and worker (internal/cli) surfaces resolve the
// identical adapter set from the identical config under the same (mocked)
// PATH conditions.
func TestRegister_SurfaceParity_Resolution(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lookPath  executor.LookPathFunc
		wantNames []string
		wantErrs  int
	}{
		{
			name:      "all binaries present",
			lookPath:  stubLookPath,
			wantNames: []string{"claude", "codex", "opencode", "pi"},
			wantErrs:  0,
		},
		{
			name:     "codex, opencode and pi missing",
			lookPath: missingLookPath,
			// claude never probes PATH (required default engine,
			// fails at exec time), so it always registers.
			wantNames: []string{"claude"},
			wantErrs:  3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got [2][]string
			for i, surface := range []Surface{SurfaceInProcess, SurfaceWorker} {
				r := executor.NewExecutorRegistry()
				Register(r, Options{Surface: surface, LookPath: tc.lookPath})
				errs := r.LoadFromConfigBestEffort(builtinConfigs())
				if len(errs) != tc.wantErrs {
					t.Errorf("surface %d: got %d load errors %v, want %d", surface, len(errs), errs, tc.wantErrs)
				}
				got[i] = loadedNames(t, r)
				if len(got[i]) != len(tc.wantNames) {
					t.Fatalf("surface %d: registered %v, want %v", surface, got[i], tc.wantNames)
				}
				for j := range tc.wantNames {
					if got[i][j] != tc.wantNames[j] {
						t.Errorf("surface %d: registered %v, want %v", surface, got[i], tc.wantNames)
					}
				}
			}
			// Identical resolution across surfaces.
			if len(got[0]) != len(got[1]) {
				t.Fatalf("surfaces diverge: in-process %v vs worker %v", got[0], got[1])
			}
			for i := range got[0] {
				if got[0][i] != got[1][i] {
					t.Errorf("surfaces diverge: in-process %v vs worker %v", got[0], got[1])
				}
			}
		})
	}
}

// TestRegister_SurfaceParity_ModelOverride proves the per-lease model
// override path (registry.Create) flows the model into the created adapter
// on BOTH surfaces for every engine. The worker surface used to drop the
// model for claude and codex.
func TestRegister_SurfaceParity_ModelOverride(t *testing.T) {
	const model = "override-model"

	for _, surface := range []Surface{SurfaceInProcess, SurfaceWorker} {
		r := executor.NewExecutorRegistry()
		Register(r, Options{Surface: surface, LookPath: stubLookPath})
		if err := r.LoadFromConfig(builtinConfigs()); err != nil {
			t.Fatalf("surface %d: LoadFromConfig: %v", surface, err)
		}

		for _, engine := range []string{"claude", "codex", "opencode", "pi"} {
			created, err := r.Create(engine, model)
			if err != nil {
				t.Fatalf("surface %d: Create(%s): %v", surface, engine, err)
			}
			if !adapterCarriesModel(created, model) {
				t.Errorf("surface %d: %s adapter dropped the model override (type %T)", surface, engine, created)
			}
		}
	}
}

// adapterCarriesModel inspects a created adapter for the given model using
// each adapter type's observable surface.
func adapterCarriesModel(created executor.Executor, model string) bool {
	switch a := created.(type) {
	case *cliexec.CLIExecutor:
		// Worker claude (--model X) and worker codex (-m X).
		for _, arg := range a.Args {
			if arg == model {
				return true
			}
		}
		return false
	case *claude.ClaudeCodeExecutor:
		return a.ConfiguredModel() == model
	case *codex.CodexExecutor:
		return a.ConfiguredModel() == model
	case *opencode.Executor:
		return a.ConfiguredModel() == model
	case *opencode.WorkerAdapter:
		return a.ConfiguredModel() == model
	case *pi.Executor:
		return a.ConfiguredModel() == model
	case *pi.WorkerAdapter:
		return a.ConfiguredModel() == model
	default:
		return false
	}
}

// TestRegister_SurfaceParity_SandboxConfig proves daemon.yaml's executor
// sandbox setting (ExecutorConfig.Sandbox) flows into the created codex
// adapter on BOTH surfaces, and that an absent sandbox keeps the historical
// default (workspace-write) exactly. The worker conversion in internal/cli
// used to drop ExecutorDefinition.Sandbox at the ExecutorConfig boundary, so
// worker codex always ran workspace-write regardless of config — the same
// silent-config-drop bug class as the cfg.Model drop fixed by #615.
func TestRegister_SurfaceParity_SandboxConfig(t *testing.T) {
	for _, tc := range []struct {
		name        string
		sandbox     string
		wantSandbox string
	}{
		{name: "explicit sandbox honored", sandbox: "read-only", wantSandbox: "read-only"},
		{name: "absent sandbox keeps workspace-write default", sandbox: "", wantSandbox: "workspace-write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, surface := range []Surface{SurfaceInProcess, SurfaceWorker} {
				r := executor.NewExecutorRegistry()
				Register(r, Options{Surface: surface, LookPath: stubLookPath})
				if err := r.LoadFromConfig([]executor.ExecutorConfig{
					{Name: "codex", Adapter: "codex", MaxConcurrent: 1, Sandbox: tc.sandbox},
				}); err != nil {
					t.Fatalf("surface %d: LoadFromConfig: %v", surface, err)
				}

				created, err := r.Get("codex")
				if err != nil {
					t.Fatalf("surface %d: Get(codex): %v", surface, err)
				}
				if got := adapterSandbox(t, created); got != tc.wantSandbox {
					t.Errorf("surface %d: codex sandbox = %q, want %q (type %T)", surface, got, tc.wantSandbox, created)
				}
			}
		})
	}
}

// adapterSandbox extracts the effective sandbox mode from a created codex
// adapter using each adapter type's observable surface: the worker adapter's
// argv (`-c sandbox_mode=<mode>`) and the in-process executor's ConfiguredSandbox.
func adapterSandbox(t *testing.T, created executor.Executor) string {
	t.Helper()
	switch a := created.(type) {
	case *cliexec.CLIExecutor:
		for i, arg := range a.Args {
			if arg == "-c" && i+1 < len(a.Args) {
				if value, ok := strings.CutPrefix(a.Args[i+1], "sandbox_mode="); ok {
					return strings.Trim(value, `"`)
				}
			}
		}
		return ""
	case *codex.CodexExecutor:
		return a.ConfiguredSandbox()
	default:
		t.Fatalf("unexpected codex adapter type %T", created)
		return ""
	}
}

// TestRegister_SurfaceParity_WorkDirConfig proves daemon.yaml's executor
// work_dir setting (ExecutorConfig.WorkDir) flows into the in-process codex
// adapter and that an absent work_dir keeps today's empty adapter default.
// The worker codex adapter intentionally does not carry WorkDir: its cwd is
// the per-lease workspace, so config must not add a `-C` argv default there.
func TestRegister_SurfaceParity_WorkDirConfig(t *testing.T) {
	for _, tc := range []struct {
		name        string
		workDir     string
		wantWorkDir string
	}{
		{name: "explicit work dir honored", workDir: "/tmp/weft-codex-default", wantWorkDir: "/tmp/weft-codex-default"},
		{name: "absent work dir keeps empty default", workDir: "", wantWorkDir: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := executor.NewExecutorRegistry()
			Register(r, Options{Surface: SurfaceInProcess, LookPath: stubLookPath})
			if err := r.LoadFromConfig([]executor.ExecutorConfig{
				{Name: "codex", Adapter: "codex", MaxConcurrent: 1, WorkDir: tc.workDir},
			}); err != nil {
				t.Fatalf("LoadFromConfig: %v", err)
			}

			created, err := r.Get("codex")
			if err != nil {
				t.Fatalf("Get(codex): %v", err)
			}
			if got := adapterWorkDir(t, created); got != tc.wantWorkDir {
				t.Errorf("codex work dir = %q, want %q (type %T)", got, tc.wantWorkDir, created)
			}
		})
	}

	t.Run("worker surface does not carry WorkDir into argv", func(t *testing.T) {
		r := executor.NewExecutorRegistry()
		Register(r, Options{Surface: SurfaceWorker, LookPath: stubLookPath})
		if err := r.LoadFromConfig([]executor.ExecutorConfig{
			{Name: "codex", Adapter: "codex", MaxConcurrent: 1, WorkDir: "/tmp/weft-codex-default"},
		}); err != nil {
			t.Fatalf("LoadFromConfig: %v", err)
		}

		created, err := r.Get("codex")
		if err != nil {
			t.Fatalf("Get(codex): %v", err)
		}
		cli, ok := created.(*cliexec.CLIExecutor)
		if !ok {
			t.Fatalf("codex adapter type = %T, want *cliexec.CLIExecutor", created)
		}
		for _, arg := range cli.Args {
			if arg == "-C" {
				t.Fatalf("worker codex args %v unexpectedly carry WorkDir via -C", cli.Args)
			}
		}
	})
}

// adapterWorkDir extracts the configured adapter-level default working
// directory from the in-process codex adapter.
func adapterWorkDir(t *testing.T, created executor.Executor) string {
	t.Helper()
	switch a := created.(type) {
	case *codex.CodexExecutor:
		return a.ConfiguredWorkDir()
	default:
		t.Fatalf("unexpected codex adapter type %T", created)
		return ""
	}
}

// TestRegister_WorkerSurface_AdapterShapes pins the worker recipes: claude
// and codex are streaming cliexec executors fed by stdin; opencode is the
// worker adapter with skip-permissions plumbed through.
func TestRegister_WorkerSurface_AdapterShapes(t *testing.T) {
	r := executor.NewExecutorRegistry()
	Register(r, Options{
		Surface:         SurfaceWorker,
		Verbosity:       coreexecutor.VerbosityQuiet,
		SkipPermissions: true,
		LookPath:        stubLookPath,
	})
	if err := r.LoadFromConfig(builtinConfigs()); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	for engine, wantStdin := range map[string]bool{"claude": true, "codex": true} {
		got, err := r.Get(engine)
		if err != nil {
			t.Fatalf("Get(%s): %v", engine, err)
		}
		cli, ok := got.(*cliexec.CLIExecutor)
		if !ok {
			t.Fatalf("%s adapter type = %T, want a streaming CLI recipe", engine, got)
		}
		if cli.Stdin != wantStdin {
			t.Errorf("%s Stdin = %v, want %v", engine, cli.Stdin, wantStdin)
		}
		if cli.Verbosity != coreexecutor.VerbosityQuiet {
			t.Errorf("%s Verbosity = %v, want VerbosityQuiet", engine, cli.Verbosity)
		}
	}

	got, err := r.Get("opencode")
	if err != nil {
		t.Fatalf("Get(opencode): %v", err)
	}
	if _, ok := got.(*opencode.WorkerAdapter); !ok {
		t.Fatalf("opencode adapter type = %T, want *opencode.WorkerAdapter", got)
	}

	got, err = r.Get("pi")
	if err != nil {
		t.Fatalf("Get(pi): %v", err)
	}
	if _, ok := got.(*pi.WorkerAdapter); !ok {
		t.Fatalf("pi adapter type = %T, want *pi.WorkerAdapter", got)
	}
}

// TestRegister_InProcessSurface_AdapterShapes pins the in-process recipes.
func TestRegister_InProcessSurface_AdapterShapes(t *testing.T) {
	r := executor.NewExecutorRegistry()
	Register(r, Options{Surface: SurfaceInProcess, LookPath: stubLookPath})
	if err := r.LoadFromConfig(builtinConfigs()); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	wantTypes := map[string]string{
		"claude":   "*claude.ClaudeCodeExecutor",
		"codex":    "*codex.CodexExecutor",
		"opencode": "*opencode.Executor",
		"pi":       "*pi.Executor",
	}
	for engine, want := range wantTypes {
		got, err := r.Get(engine)
		if err != nil {
			t.Fatalf("Get(%s): %v", engine, err)
		}
		if typeName := fmt.Sprintf("%T", got); typeName != want {
			t.Errorf("%s adapter type = %s, want %s", engine, typeName, want)
		}
	}
}

// TestRegister_NilLookPathDefaults ensures a nil LookPath falls back to
// exec.LookPath rather than panicking (production call sites pass nil).
func TestRegister_NilLookPathDefaults(t *testing.T) {
	r := executor.NewExecutorRegistry()
	Register(r, Options{Surface: SurfaceWorker})
	// Loading codex/opencode/pi must not panic; result depends on the real
	// PATH, so only claude's presence is asserted.
	_ = r.LoadFromConfigBestEffort(builtinConfigs())
	if _, err := r.Get("claude"); err != nil {
		t.Fatalf("claude must always register: %v", err)
	}
}
