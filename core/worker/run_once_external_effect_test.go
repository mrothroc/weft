//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"

	"wefthq.dev/weft/core/executor"
)

func TestRunOnceExternalEffectRecoveryNoFallback(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		for _, mode := range []string{"violation", "recovery", "recovery-refused", "refused"} {
			name := mode + "/flat"
			if workflow {
				name = mode + "/workflow"
			}
			t.Run(name, func(t *testing.T) {
				f := newTrustWorkspace(t, false)
				if !workflow {
					f.lease.Workflow = nil
				}
				f.lease.LeaseTimeout = 5 * time.Minute
				remote := filepath.Join(t.TempDir(), "remote.git")
				trustGit(t, f.repo, "init", "--bare", "-q", remote)
				trustGit(t, f.repo, "remote", "add", "origin", remote)
				backend := &poolEffectBackend{}
				if mode == "refused" || mode == "recovery-refused" {
					backend.terminalErr = errors.New("fixture terminal refusal")
				}
				engine := &trustEngine{run: func(ws *executor.Workspace) {
					if mode == "recovery" || mode == "recovery-refused" {
						if err := os.RemoveAll(remote); err != nil {
							t.Fatal(err)
						}
					} else {
						trustGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/violation")
					}
				}}
				factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
				gates := approvingGates()
				runner := NewRunOnceExecutor(RunOnceConfig{Workflow: NewWorkflowRunner(backend, factory, f.provider, gates), Reporter: backend, Provisioner: f.provider, EngineFactory: factory, Gates: gates})
				observation, err := runner.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1})
				trace := backend.trace.snapshot()
				if slices.Contains(trace, "fail") || slices.Contains(trace, "complete") || engine.calls != 1 {
					t.Fatalf("dependent/fallback effect trace=%v calls=%d err=%v", trace, engine.calls, err)
				}
				switch mode {
				case "recovery":
					// An unsettled external-effect observation ends the acquisition
					// with exactly one confirmed inspection escalation naming the cause.
					var recovery *executor.ExternalEffectRecoveryError
					var handled *executor.HandledRunError
					if !errors.As(err, &recovery) || !errors.As(err, &handled) || handled.Reason != "EXTERNAL_EFFECT_RECOVERY_REQUIRED" {
						t.Fatalf("recovery outcome lost its cause or handling: %v", err)
					}
					if observation.Terminal.Kind != executor.TerminalReportEscalate || !observation.Terminal.Confirmed || countTrace(trace, "escalate") != 1 {
						t.Fatalf("recovery did not settle one escalation: %+v %v", observation, trace)
					}
					event := backend.escalation
					if event == nil || event.Reason != "EXTERNAL_EFFECT_RECOVERY_REQUIRED" || !strings.HasPrefix(event.Question, "External-effect recovery required") ||
						event.Metadata["external_effect_reason"] == "" || event.Metadata["scope"] != executor.ExternalEffectScope {
						t.Fatalf("recovery escalation event = %+v", event)
					}
				case "recovery-refused":
					// A refused report keeps the typed recovery cause and its
					// refusal; nothing is retried or reported a second time.
					var recovery *executor.ExternalEffectRecoveryError
					var refusal *executor.TerminalReportError
					if !errors.As(err, &recovery) || !errors.As(err, &refusal) || observation.Terminal.Confirmed || countTrace(trace, "escalate") != 1 {
						t.Fatalf("refused recovery escalation: %+v %v %v", observation, trace, err)
					}
				case "refused":
					var refusal *executor.TerminalReportError
					var violation *executor.ExternalEffectViolationError
					if !errors.As(err, &refusal) || !errors.As(err, &violation) || observation.Terminal.Confirmed {
						t.Fatalf("refusal lost evidence or reported: %+v %v", observation, err)
					}
				default:
					var violation *executor.ExternalEffectViolationError
					if !errors.As(err, &violation) || observation.Terminal.Kind != executor.TerminalReportEscalate || !observation.Terminal.Confirmed {
						t.Fatalf("missing typed escalation: %+v %v", observation, err)
					}
				}
			})
		}
	}
}

func TestRunOnceExternalEffectProfileRequired(t *testing.T) {
	lease := terminalLease()
	lease.Workflow = nil
	lease.LeaseTimeout = 5 * time.Minute
	backend := &poolEffectBackend{}
	calls := 0
	runner := NewRunOnceExecutor(RunOnceConfig{Reporter: backend, Provisioner: &wfMockProvisioner{rootDir: t.TempDir()}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
		return workerRuntimeEngineFunc(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
			calls++
			return gate.StageOutput{}, nil
		}), nil
	}, Gates: approvingGates()})
	_, err := runner.RunOnce(t.Context(), RunInput{Lease: *lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1, ResultExpectation: "workspace_result"})
	var profile *executor.ExternalEffectProfileError
	if !errors.As(err, &profile) || calls != 0 {
		t.Fatalf("named result lacked profile admission: calls=%d err=%v", calls, err)
	}
}

func countTrace(trace []string, entry string) int {
	n := 0
	for _, item := range trace {
		if item == entry {
			n++
		}
	}
	return n
}
