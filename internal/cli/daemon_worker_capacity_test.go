package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func capacityLookup(t *testing.T, available ...string) {
	t.Helper()
	old := engineLookPath
	engineLookPath = func(name string) (string, error) {
		if slices.Contains(available, name) {
			return "/test/bin/" + name, nil
		}
		return "", fmt.Errorf("%s unavailable", name)
	}
	t.Cleanup(func() { engineLookPath = old })
}

func capacityConfig(global int, defs ...daemon.ExecutorDefinition) *daemon.Config {
	cfg := daemon.DefaultConfig()
	cfg.MaxConcurrent = global
	cfg.Executors = slices.Clone(defs)

	return cfg
}
func capacityExecutor(name, adapter string, limit int) daemon.ExecutorDefinition {
	return daemon.ExecutorDefinition{Name: name, Adapter: adapter, MaxConcurrent: limit}
}

func capacityIdentity(cfg *daemon.Config, root string) (coreworker.WorkerIdentity, error) {
	setup, err := prepareWorkerExecution(context.Background(), cfg, root, "capacity-worker", executor.VerbosityDefault)
	return setup.identity, err
}
func capacityTestIdentity(t *testing.T, root, preset string) coreworker.WorkerIdentity {
	t.Helper()
	capacityLookup(t, "codex")
	setup, err := prepareWorkerExecution(context.Background(), capacityConfig(3, capacityExecutor("codex", "codex", 2)), root, preset, executor.VerbosityDefault)
	if err != nil {
		t.Fatal(err)
	}
	return setup.identity
}

func TestWorkerCapacityPrecedence(t *testing.T) {
	capacityLookup(t, "codex")
	for _, tc := range []struct {
		name   string
		global int
		defs   []daemon.ExecutorDefinition
		want   int
	}{
		{"executor", 3, []daemon.ExecutorDefinition{capacityExecutor("codex", "codex", 2)}, 2},
		{"mixed", 4, []daemon.ExecutorDefinition{capacityExecutor("a", "codex", 3), capacityExecutor("b", "codex", 1)}, 1},
		{"reverse", 4, []daemon.ExecutorDefinition{capacityExecutor("b", "codex", 1), capacityExecutor("a", "codex", 3)}, 1},
		{"available-only", 4, []daemon.ExecutorDefinition{capacityExecutor("a", "codex", 3), capacityExecutor("b", "opencode", 1)}, 3},
		{"equal", 2, []daemon.ExecutorDefinition{capacityExecutor("codex", "codex", 2)}, 2},
		{"serial", 1, []daemon.ExecutorDefinition{capacityExecutor("codex", "codex", 1)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := capacityIdentity(capacityConfig(tc.global, tc.defs...), t.TempDir())
			if tc.name == "available-only" {
				var unavailable *executor.EngineUnavailableError
				if !errors.As(err, &unavailable) {
					t.Fatalf("declared unavailable engine was silently dropped: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if id.MaxParallel != tc.want {
				t.Fatalf("%s configured capacity = %d, want %d", tc.name, id.MaxParallel, tc.want)
			}
		})
	}
	t.Run("preset", func(t *testing.T) {
		root := capacityProject(t, "max_concurrent: 3\nenabled_executors: [codex]\n")
		cfg, err := loadDaemonConfig(root, "")
		if err != nil {
			t.Fatal(err)
		}
		id, err := capacityIdentity(cfg, root)
		if err != nil {
			t.Fatal(err)
		}
		if id.MaxParallel != 1 {
			t.Fatalf("preset-defaulted capacity = %d, want 1", id.MaxParallel)
		}
	})
}

func TestWorkerCapacityInheritedSelection(t *testing.T) {
	capacityLookup(t)
	root := capacityProject(t, "max_concurrent: 3\nenabled_executors: [claude]\n")
	cfg, err := loadDaemonConfig(root, "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := capacityIdentity(cfg, root)
	if err != nil {
		t.Fatal(err)
	}
	if id.MaxParallel != 2 {
		t.Fatalf("inherited selection capacity = %d, want 2", id.MaxParallel)
	}
}

func capacityProject(t *testing.T, yaml string) string {
	t.Helper()
	root := capacityDaemonDir(t, yaml)
	markProjectFixture(t, root)
	return root
}

func capacityDaemonDir(t *testing.T, yaml string) string {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

const capacityYAML = "max_concurrent: 3\nexecutors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 2\n"

func TestWorkerSetupRejectsInvalidConfig(t *testing.T) {
	capacityLookup(t, "codex", "claude")
	for _, tc := range []struct {
		name string
		cfg  *daemon.Config
		want string
	}{
		{"exceeds", capacityConfig(2, capacityExecutor("codex", "codex", 3)), "exceeds global max_concurrent"},
		{"global-zero", capacityConfig(0, capacityExecutor("codex", "codex", 1)), "max_concurrent must be > 0"},
		{"executor-zero", capacityConfig(3, capacityExecutor("codex", "codex", 0)), "max_concurrent must be > 0"},
		{"empty", capacityConfig(3), "at least one executor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := capacityIdentity(tc.cfg, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted configuration error containing %q, got %v", tc.want, err)
			}
		})
	}
	t.Run("timing", func(t *testing.T) {
		cfg := daemon.DefaultConfig()
		cfg.SessionTimeout = 0
		_, err := capacityIdentity(cfg, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "session_timeout") {
			t.Fatalf("invalid timing accepted: %v", err)
		}
	})
	t.Run("dedicated", func(t *testing.T) {
		cfg := daemon.DefaultConfig()
		cfg.WorkspacePolicy = "dedicated"
		_, err := capacityIdentity(cfg, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "requires max_concurrent == 1") {
			t.Fatalf("invalid dedicated cap accepted: %v", err)
		}
	})
	t.Run("nil", func(t *testing.T) {
		_, err := capacityIdentity(nil, t.TempDir())
		if err == nil {
			t.Fatal("nil configuration accepted")
		}
	})

	t.Run("inherited", func(t *testing.T) {
		root := capacityProject(t, "max_concurrent: 1\n")
		cfg, err := loadDaemonConfig(root, "")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Executors[0].MaxConcurrent != 2 {
			t.Fatal("fixture did not inherit executor cap 2")
		}
		_, err = capacityIdentity(cfg, root)
		want := `invalid daemon config: executor[0] "claude": max_concurrent (2) exceeds global max_concurrent (1)`
		if err == nil || err.Error() != want {
			t.Fatalf("inherited executor/global conflict was accepted: %v; want %s", err, want)
		}
	})
}

func TestWorkerSetupRejectsUnavailableDeclaration(t *testing.T) {
	capacityLookup(t)
	_, err := capacityIdentity(capacityConfig(3, capacityExecutor("codex", "codex", 2)), t.TempDir())
	var unavailable *executor.EngineUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected typed declared-engine refusal, got %v", err)
	}
}
func TestWorkerPersistentCapacity(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	capacityLookup(t, "codex")
	root := t.TempDir()
	capacityCommittedRepo(t, root)
	id, err := capacityIdentity(capacityConfig(3, capacityExecutor("codex", "codex", 2)), root)
	if err != nil {
		t.Fatal(err)
	}
	if id.MaxParallel != 2 {
		t.Fatalf("persistent max_parallel = %d, want 2", id.MaxParallel)
	}
}

func TestWorkerRegisterConfiguredCapacity(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	capacityLookup(t, "codex")
	for _, tc := range []struct {
		name                 string
		explicit, persistent bool
		want                 int
	}{
		{"project", false, false, 2}, {"explicit", true, false, 1}, {"persistent", false, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := capacityProject(t, capacityYAML)
			t.Chdir(root)
			t.Setenv("HOME", t.TempDir())
			if tc.persistent {
				capacityCommittedRepo(t, root)
			}
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			cmd.SetErr(&bytes.Buffer{})
			cmd.Flags().String("config", "", "")
			if tc.explicit {
				alt := capacityProject(t, strings.ReplaceAll(capacityYAML, "max_concurrent: 2", "max_concurrent: 1"))
				if err := cmd.Flags().Set("config", filepath.Join(alt, ".weft", "daemon.yaml")); err != nil {
					t.Fatal(err)
				}
			}
			sentinel := errors.New("registration captured")
			stubWorkerOperators(t, workerOperatorStubs{register: func(_ context.Context, id coreworker.WorkerIdentity, _ string) (string, error) {
				if id.MaxParallel != tc.want {
					t.Errorf("%s registered max_parallel = %d, want %d", tc.name, id.MaxParallel, tc.want)
				}
				if !slices.Equal(id.Engines, []string{"codex"}) {
					t.Errorf("registered engines = %v, want [codex]", id.Engines)
				}
				return "", sentinel
			}})
			bindProcessProject(t)
			if err := runWorkerRegister(cmd, "test-scope"); !errors.Is(err, sentinel) {
				t.Fatalf("register: %v", err)
			}
		})
	}
}

func TestWorkerRegisterRequiresProjectBeforePinOrProvider(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root := capacityDaemonDir(t, capacityYAML)
	t.Chdir(root)
	previous := activeProjectLocation
	activeProjectLocation = &projectLocation{}
	t.Cleanup(func() { activeProjectLocation = previous })
	stubWorkerOperators(t, workerOperatorStubs{register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
		t.Fatal("empty root reached provider registration")
		return "", nil
	}})
	saved := workerPinPathFn
	t.Cleanup(func() { workerPinPathFn = saved })
	workerPinPathFn = func(string) (string, error) {
		t.Fatal("empty root reached pin inspection")
		return "", nil
	}
	cmd := admissionWorkerCmd(filepath.Join(root, ".weft", "daemon.yaml"), false)
	cmd.SetContext(t.Context())
	bindProcessProject(t)
	err := runWorkerRegister(cmd, "fixture-scope")
	var refusal *NavigationalError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "NO_PROJECT_STORE") ||
		!strings.Contains(refusal.Suggestion, "Run from a weft project") {
		t.Fatalf("missing project must refuse before registration: %v", err)
	}
	t.Log(err)
}

func TestWorkerPersistentCapacityHasNoSerializationWarning(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	capacityLookup(t, "codex")
	for _, limit := range []int{1, 2} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			root := t.TempDir()
			capacityCommittedRepo(t, root)
			setup, err := prepareWorkerExecution(context.Background(), capacityConfig(3, capacityExecutor("codex", "codex", limit)), root, "", executor.VerbosityQuiet)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			setup.logCapacity()
			if !strings.Contains(output.String(), "worker concurrency configured") {
				t.Fatalf("slog capture missing concurrency diagnostic: %s", output.String())
			}
			if strings.Contains(output.String(), "WORKER_PERSISTENT_PROJECT_SERIALIZED") || strings.Contains(output.String(), "persistent_project_serialized") {
				t.Fatalf("unexpected WORKER_PERSISTENT_PROJECT_SERIALIZED: %s", output.String())
			}
		})
	}
}

func TestWorkerCapacityDiagnostic(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	capacityLookup(t, "codex")
	for _, tc := range []struct {
		name       string
		global     int
		defs       []daemon.ExecutorDefinition
		persistent bool
		want       string
		capacity   int
	}{
		{"executor", 3, []daemon.ExecutorDefinition{capacityExecutor("codex", "codex", 1)}, false, "executor_limit:codex", 1},
		{"global", 2, []daemon.ExecutorDefinition{capacityExecutor("codex", "codex", 2)}, false, "global_limit", 2},
		{"tie", 3, []daemon.ExecutorDefinition{capacityExecutor("z", "codex", 1), capacityExecutor("a", "codex", 1)}, false, "executor_limit:a", 1},
		{"persistent", 3, []daemon.ExecutorDefinition{capacityExecutor("codex", "codex", 2)}, true, "executor_limit:codex", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.persistent {
				capacityCommittedRepo(t, root)
			}
			setup, err := prepareWorkerExecution(context.Background(), capacityConfig(tc.global, tc.defs...), root, "", executor.VerbosityDefault)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(old) })
			setup.logCapacity()
			if !strings.Contains(output.String(), `level=INFO msg="worker concurrency configured"`) {
				t.Fatalf("missing INFO worker concurrency configured: %s", output.String())
			}
			if !strings.Contains(output.String(), "limiting_reason="+tc.want) {
				t.Fatalf("limiting_reason: want %s, got %s", tc.want, output.String())
			}
			if !strings.Contains(output.String(), "available_executor_limits=") {
				t.Fatal("missing available executor limits")
			}
			for _, def := range tc.defs {
				if !strings.Contains(output.String(), fmt.Sprintf("%s=%d", def.Name, def.MaxConcurrent)) {
					t.Fatalf("missing available executor limit: %s", output.String())
				}
			}
			for _, field := range []string{fmt.Sprintf("global_max_concurrent=%d", tc.global), fmt.Sprintf("configured_capacity=%d", tc.capacity), fmt.Sprintf("max_parallel=%d", setup.identity.MaxParallel)} {
				if !strings.Contains(output.String(), field) {
					t.Fatalf("missing %s: %s", field, output.String())
				}
			}
		})
	}
}

func TestWorkerSetupValidationBoundary(t *testing.T) {
	capacityLookup(t, "codex")
	root := capacityProject(t, "max_concurrent: 1\n")
	t.Chdir(root)
	t.Setenv("HOME", root)
	cfg, err := loadDaemonConfig(root, "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetErr(io.Discard)
	ready := false
	err = runWorkerMode(cmd, cfg, root, executor.VerbosityDefault, "", func() error { ready = true; return nil }, runtimepath.Inputs{})
	if err == nil || !strings.Contains(err.Error(), "exceeds global max_concurrent") {
		t.Fatalf("startup wanted configuration error, got %v", err)
	}
	if ready {
		t.Fatal("invalid configuration reached readiness")
	}
	stubWorkerOperators(t, workerOperatorStubs{register: func(context.Context, coreworker.WorkerIdentity, string) (string, error) {
		t.Fatal("invalid configuration reached registration")
		return "", nil
	}})
	bindProcessProject(t)
	err = runWorkerRegister(cmd, "test-scope")
	if err == nil || !strings.Contains(err.Error(), "exceeds global max_concurrent") {
		t.Fatalf("registration wanted configuration error, got %v", err)
	}
}

func TestWorkerCredentialStartupDoesNotReregister(t *testing.T) {
	inner := &stubLifecycle{}
	lifecycle := newPreRegisteredLifecycle(inner, "credential-worker")
	if _, err := lifecycle.Register(context.Background(), coreworker.WorkerIdentity{MaxParallel: 2}); err != nil {
		t.Fatal(err)
	}
	if inner.registerCalls.Load() != 0 {
		t.Fatal("credential startup called operator registration")
	}
	if inner.heartbeatCalls.Load() != 1 {
		t.Fatalf("heartbeat calls = %d, want 1", inner.heartbeatCalls.Load())
	}
}
