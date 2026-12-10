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
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestPiEngineExitOutcome(t *testing.T) {
	for _, surface := range []struct {
		name string
		kind builtins.Surface
	}{
		{"inprocess", builtins.SurfaceInProcess},
		{"worker", builtins.SurfaceWorker},
	} {
		t.Run(surface.name, func(t *testing.T) {
			t.Run("provider_rate_limit", func(t *testing.T) {
				stream := executortest.PiHeader + executortest.PiMessage("error", "", "429: exhausted") + executortest.PiSettled
				assertPiEngineExitOutcome(t, surface.kind, executortest.PiStreamScript(stream), "ENGINE_RATE_LIMITED", "engine_rate_limited")
			})
			t.Run("unknown_nonzero", func(t *testing.T) {
				assertPiEngineExitOutcome(t, surface.kind, "printf 'unexpected engine exit\n' >&2\nexit 1\n", coreexecutor.EscalationReasonEngineCrash, "failed")
			})
			// An engine that cannot authenticate is an operator configuration
			// problem, not a crash: both the provider's 401 and pi's own refusal
			// to start without a credential reach the operator typed, with a remedy.
			t.Run("provider_rejected_credential", func(t *testing.T) {
				stream := executortest.PiHeader + executortest.PiMessage("error", "", "401: unauthorized") + executortest.PiSettled
				out, runErr := assertPiEngineExitOutcome(t, surface.kind, executortest.PiStreamScript(stream), engineUnauthenticated, "engine_unauthenticated")
				assertUnauthenticatedDiagnostic(t, out, runErr)
			})
			t.Run("missing_credential", func(t *testing.T) {
				script := "printf 'No API key found for openrouter.\n\nUse /login to log into a provider via OAuth or API key.\n' >&2\nexit 1\n"
				out, runErr := assertPiEngineExitOutcome(t, surface.kind, script, engineUnauthenticated, "engine_unauthenticated")
				assertUnauthenticatedDiagnostic(t, out, runErr)
			})
		})
	}
}

// engineUnauthenticated is spelled out so a missing reason fails these
// assertions rather than the build.
const engineUnauthenticated = "ENGINE_UNAUTHENTICATED"

func assertUnauthenticatedDiagnostic(t *testing.T, out dispatch.DispatchOutcome, runErr error) {
	t.Helper()
	d := dispatch.DiagnoseAdhoc(out, runErr)
	if d == nil || d.ErrorKind != "adhoc_dispatch_run_failed" || d.ReasonCode != engineUnauthenticated {
		t.Fatalf("ad hoc diagnostic = %+v, want run failure with reason_code %s", d, engineUnauthenticated)
	}
	if !strings.Contains(d.NextStep, "Log in to the engine's model provider") {
		t.Fatalf("ad hoc next_step %q names no login remedy", d.NextStep)
	}
}

func assertPiEngineExitOutcome(t *testing.T, surface builtins.Surface, script, wantReason, wantOutcome string) (dispatch.DispatchOutcome, error) {
	t.Helper()
	workspace := t.TempDir()
	binary := filepath.Join(t.TempDir(), "pig")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nwhile IFS= read -r line; do :; done\n"+script)
	registry := executor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{Surface: surface, Verbosity: coreexecutor.VerbosityQuiet, LookPath: func(string) (string, error) { return binary, nil }})
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "pig", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	engine, err := runcomposition.EngineFactoryFromRegistry(registry)("pig")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(executor.Quest{Task: executor.TaskIdentity{ID: "fixture", Title: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	source := &deadlineSource{}
	lease := coreexecutor.TaskLease{TaskID: "fixture", LeaseToken: "token", RequiredEngine: "pig", TaskSpec: spec}
	runtime := coreexecutor.NewRunnerRuntime(lease, deadlineWorkspace{workspace}, engine, nil, source)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runErr := runtime.Run(ctx)
	receipt := runtime.TerminalReceipt()
	if !receipt.Confirmed || receipt.Kind != coreexecutor.TerminalReportFail || len(source.reports) != 1 {
		t.Fatalf("expected one confirmed Fail, got %+v, reports=%d, error=%v", receipt, len(source.reports), runErr)
	}
	var handled *coreexecutor.HandledRunError
	if !errors.As(runErr, &handled) || handled.Reason != wantReason {
		t.Errorf("terminal classification = %v, want %s", runErr, wantReason)
	}
	out := dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: receipt}}
	outcome, code := dispatch.ClassifyOutcome(out, runErr)
	if outcome != wantOutcome || code != 5 {
		t.Errorf("dispatch outcome = %s/%d, want %s/5", outcome, code, wantOutcome)
	}
	return out, runErr
}
