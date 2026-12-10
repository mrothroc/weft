//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
)

func TestWorkerUnknownEngineTypedRefusal(t *testing.T) {
	capacityLookup(t, "pi")
	registry := mustWorkerRegistry(t, capacityConfig(1, capacityExecutor("pi", "pi", 1)), t.TempDir(), executor.VerbosityQuiet)
	for _, name := range []string{"missing-engine", ""} {
		for _, workflow := range []bool{false, true} {
			_, err := buildEngineFactoryFromRegistry(registry)(name)
			var coded interface{ ReasonCode() string }
			want := "STAGE_ENGINE_UNAVAILABLE"
			if name == "" {
				want = "EXECUTOR_REQUIRED"
			}
			if !errors.As(err, &coded) || coded.ReasonCode() != want {
				t.Errorf("engine %q: wanted typed %s, got %T: %v", name, want, err, err)
			}
			backend := &resolutionPoolReporter{}
			factory := buildEngineFactoryFromRegistry(registry)
			provisioner := &legacyWorkflowProvisioner{root: t.TempDir()}
			lease := executor.TaskLease{Run: executor.RunBinding{RunID: "fixture-run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: "token", Generation: "epoch"}}, TaskID: "item", LeaseToken: "token", LeaseGeneration: "epoch", RequiredEngine: name, LeaseTimeout: time.Minute}
			if workflow {
				lease.Workflow = &executor.WorkflowSpec{ProcessYAML: legacyOpaqueWorkflow}
			}
			runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: backend, Provisioner: provisioner, EngineFactory: factory})
			out, runErr := runner.RunOnce(t.Context(), worker.RunInput{Lease: lease, Authority: backend, NextSequence: 1, RenewalCadence: 10 * time.Second})
			if !errors.As(runErr, &coded) || coded.ReasonCode() != want || backend.fails != 1 || !out.Terminal.Confirmed || out.Terminal.Kind != executor.TerminalReportFail {
				t.Errorf("worker workflow=%v lost typed cause/report: %v %+v reports=%d", workflow, runErr, out.Terminal, backend.fails)
			}
		}
	}
}

type resolutionPoolReporter struct{ fails int }

func (*resolutionPoolReporter) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (*resolutionPoolReporter) AckTask(context.Context, string) error               { return nil }
func (*resolutionPoolReporter) Progress(context.Context, string, int, string) error { return nil }
func (*resolutionPoolReporter) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
func (*resolutionPoolReporter) Complete(context.Context, string, executor.RunResult) error {
	return errors.New("unexpected complete")
}
func (r *resolutionPoolReporter) Fail(context.Context, string, string) error { r.fails++; return nil }
func (*resolutionPoolReporter) Escalate(context.Context, string, executor.EscalationEvent) error {
	return errors.New("unexpected escalation")
}
func (*resolutionPoolReporter) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	now := time.Now().UTC()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}

func TestWorkerBuiltinEngineWithoutDaemonEntry(t *testing.T) {
	capacityLookup(t, "pi", "codex")
	registry := mustWorkerRegistry(t, capacityConfig(2, capacityExecutor("codex", "codex", 2)), t.TempDir(), executor.VerbosityQuiet)
	if _, err := registry.Get("pi"); err != nil {
		t.Fatalf("built-in omitted from daemon config unavailable to worker: %v", err)
	}
}

func TestConfiguredOverrideRefusedAtExecutionInitialization(t *testing.T) {
	capacityLookup(t, "codex")
	cfg := capacityConfig(2, daemon.ExecutorDefinition{Name: "codex", Adapter: "pi", MaxConcurrent: 1})
	_, err := prepareWorkerExecution(t.Context(), cfg, t.TempDir(), "fixture", executor.VerbosityQuiet)
	var coded interface{ ReasonCode() string }
	if !errors.As(err, &coded) || coded.ReasonCode() != "STAGE_ENGINE_UNAVAILABLE" {
		t.Fatalf("broken declared override must refuse typed before worker registration: %T %v", err, err)
	}
}
