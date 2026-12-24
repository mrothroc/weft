//go:build darwin || linux

package builtins_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

const environmentProblemSecret = "sk-1234567890abcdefghijkl"

type environmentProblemAdapter struct {
	name string
	run  func(t *testing.T, report, kind string)
}

func TestAdapterEmitsEnvironmentProblem(t *testing.T) {
	const detail = "engine detail token " + environmentProblemSecret
	for _, kind := range []string{"missing_input", "credential", "tool_failure", "other"} {
		report := "ENVIRONMENT_PROBLEM/v1 " + kind + " " + detail
		for _, adapter := range environmentProblemAdapters() {
			t.Run(adapter.name+"/"+kind, func(t *testing.T) {
				adapter.run(t, report, kind)
			})
		}
	}
}

func TestMalformedEnvironmentProblemSettlesPlainFailure(t *testing.T) {
	report := "ENVIRONMENT_PROBLEM/v1 bogus kind token " + environmentProblemSecret
	for _, adapter := range environmentProblemAdapters() {
		t.Run(adapter.name, func(t *testing.T) {
			source, runErr := adapter.execute(t, report)
			if runErr == nil {
				t.Fatal("malformed report settled as silent success")
			}
			var handled *coreexecutor.HandledRunError
			if errors.As(runErr, &handled) && handled.Reason == coreexecutor.EnvironmentProblemCode {
				t.Fatalf("malformed report finalized as ENVIRONMENT_PROBLEM: %v", runErr)
			}
			var problem *coreexecutor.EnvironmentProblemError
			if errors.As(runErr, &problem) {
				t.Fatalf("malformed report produced a typed environment problem: %v", runErr)
			}
			if len(source.reports) != 1 {
				t.Fatalf("reports = %v", source.reports)
			}
			reason := source.reports[0]
			if strings.Contains(reason, "ENVIRONMENT_PROBLEM/v1") || strings.Contains(reason, environmentProblemSecret) {
				t.Fatalf("malformed report escaped as a typed or leaking failure: %q", reason)
			}
		})
	}
}

func environmentProblemAdapters() []environmentProblemAdapter {
	return []environmentProblemAdapter{
		{"stdio", runStdioEnvironmentProblem},
		{"cliexec", runCLIExecEnvironmentProblem},
		{"claude", func(t *testing.T, report, kind string) {
			runBuiltinEnvironmentProblem(t, "claude", report, kind)
		}},
		{"codex", func(t *testing.T, report, kind string) {
			runBuiltinEnvironmentProblem(t, "codex", report, kind)
		}},
	}
}

func (a environmentProblemAdapter) execute(t *testing.T, report string) (*deadlineSource, error) {
	t.Helper()
	switch a.name {
	case "stdio":
		return executeStdioEnvironmentProblem(t, report)
	case "cliexec":
		return executeCLIExecEnvironmentProblem(t, report)
	default:
		return executeBuiltinEnvironmentProblem(t, a.name, report, builtins.SurfaceInProcess)
	}
}

func runStdioEnvironmentProblem(t *testing.T, report, kind string) {
	t.Helper()
	source, runErr := executeStdioEnvironmentProblem(t, report)
	assertEnvironmentProblemFinalization(t, source, runErr, kind)
}

func executeStdioEnvironmentProblem(t *testing.T, report string) (*deadlineSource, error) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"action":        "failed",
		"task_id":       "fixture",
		"reason":        report,
		"attempt_count": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "engine")
	script := "#!/bin/sh\nset -eu\ncat >/dev/null\nprintf '%s\\n' '" + shellQuote(string(payload)) + "'\nexit 0\n"
	executortest.WriteFakeEngine(t, binary, script)
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("stdio", stdio.NewFactory())
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "fixture", Adapter: "stdio", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	return runEnvironmentProblemRuntime(t, registry, t.TempDir())
}

func runCLIExecEnvironmentProblem(t *testing.T, report, kind string) {
	t.Helper()
	source, runErr := executeCLIExecEnvironmentProblem(t, report)
	assertEnvironmentProblemFinalization(t, source, runErr, kind)
}

func executeCLIExecEnvironmentProblem(t *testing.T, report string) (*deadlineSource, error) {
	t.Helper()
	binary := writeRawEnvironmentProblemEngine(t, report)
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("cliexec", func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		return &cliexec.CLIExecutor{AdapterKind: "cliexec", Binary: cfg.BinaryPath, Stdin: true, Verbosity: coreexecutor.VerbosityQuiet}, nil
	})
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "fixture", Adapter: "cliexec", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	return runEnvironmentProblemRuntime(t, registry, t.TempDir())
}

func runBuiltinEnvironmentProblem(t *testing.T, adapter, report, kind string) {
	t.Helper()
	for _, surface := range []struct {
		name string
		kind builtins.Surface
	}{
		{"inprocess", builtins.SurfaceInProcess},
		{"worker", builtins.SurfaceWorker},
	} {
		t.Run(surface.name, func(t *testing.T) {
			source, runErr := executeBuiltinEnvironmentProblem(t, adapter, report, surface.kind)
			assertEnvironmentProblemFinalization(t, source, runErr, kind)
		})
	}
}

func executeBuiltinEnvironmentProblem(t *testing.T, adapter, report string, surface builtins.Surface) (*deadlineSource, error) {
	t.Helper()
	binary := writeRawEnvironmentProblemEngine(t, report)
	registry := executor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{
		Surface:   surface,
		Verbosity: coreexecutor.VerbosityQuiet,
		LookPath:  func(string) (string, error) { return binary, nil },
	})
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "fixture", Adapter: adapter, BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	return runEnvironmentProblemRuntime(t, registry, t.TempDir())
}

func writeRawEnvironmentProblemEngine(t *testing.T, report string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "engine")
	// Exit 5 exercises the normal failure path; the report must be decoded
	// before exit classification turns it into a plain engine failure.
	script := "#!/bin/sh\nset -eu\ncat >/dev/null\nprintf '%s\\n' '" + shellQuote(report) + "'\nexit 5\n"
	executortest.WriteFakeEngine(t, binary, script)
	return binary
}

func shellQuote(value string) string {
	return strings.ReplaceAll(value, "'", "'\\''")
}

func runEnvironmentProblemRuntime(t *testing.T, registry *executor.ExecutorRegistry, workspace string) (*deadlineSource, error) {
	t.Helper()
	engine, err := runcomposition.EngineFactoryFromRegistry(registry)("fixture")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(executor.Quest{Task: executor.TaskIdentity{ID: "fixture", Title: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	source := &deadlineSource{}
	lease := coreexecutor.TaskLease{TaskID: "fixture", LeaseToken: "token", RequiredEngine: "fixture", TaskSpec: spec}
	runtime := coreexecutor.NewRunnerRuntime(lease, deadlineWorkspace{workspace}, engine, nil, source)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return source, runtime.Run(ctx)
}

func assertEnvironmentProblemFinalization(t *testing.T, source *deadlineSource, runErr error, kind string) {
	t.Helper()
	var handled *coreexecutor.HandledRunError
	if !errors.As(runErr, &handled) || handled.Reason != coreexecutor.EnvironmentProblemCode {
		t.Fatalf("run err = %v, reports=%v", runErr, source.reports)
	}
	if len(source.reports) != 1 {
		t.Fatalf("reports = %v", source.reports)
	}
	report := source.reports[0]
	prefix := "ENVIRONMENT_PROBLEM/v1 " + kind + " "
	if !strings.HasPrefix(report, prefix) {
		t.Fatalf("report = %q, want prefix %q", report, prefix)
	}
	if strings.Contains(report, environmentProblemSecret) {
		t.Fatalf("report leaked secret: %q", report)
	}
	if !strings.Contains(report, "[REDACTED]") {
		t.Fatalf("report did not retain redacted detail: %q", report)
	}
}
