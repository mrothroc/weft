//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

const modelPreflightWorkflow = `process: {name: model-preflight}
initial: compose
states:
 - {name: compose, executor_action: compose, execution: {}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [done]}
`

type modelPreflightSource struct {
	preflightBackend
	reasons []string
	err     error
}

func (s *modelPreflightSource) Fail(ctx context.Context, token, reason string) error {
	s.reasons = append(s.reasons, reason)
	_ = s.preflightBackend.Fail(ctx, token, reason)
	return s.err
}

// Exercise standalone, shared-seam and polling callers; do not substitute a
// direct CheckStageModels call for the worker wiring under test.
func TestWorkflowStageModelsBeforeEffects(t *testing.T) {
	for _, path := range []string{"inline", "name-only", "run-once", "redispatch", "terminal-refused"} {
		t.Run(path, func(t *testing.T) {
			w, lease, _, gates, calls, state := preflightRunner(t, modelPreflightWorkflow, "compose")
			lease.Run.Placement = "pool"
			lease.LeaseTimeout = time.Minute
			if path == "redispatch" {
				// Current host redispatch already checks models/executor before writes:
				// internal/daemon/dispatch/redispatch.go:32, :143, :164. This is a received
				// invalid lease from an older/external producer, not that admission path.
				lease.Run.RunID = "redispatched-run"
				lease.Run.PredecessorRunID = "prior-run"
				lease.ResumeDecisions = []executor.ResumeDecision{{Answer: "retry"}}
			}
			state.c.Run = lease.Run
			lease.Contract.ExecutorDefaults["fixture"] = executor.ExecutorDefaults{Adapter: "codex"}
			source := &modelPreflightSource{}
			if path == "terminal-refused" {
				source.err = errors.New("terminal unavailable")
			}
			w.reporter = source
			physical := &isolatedRunState{artifactRunState: *state}
			checkpoints := newCPMockCheckpointStore()
			checkpoints.checkpoints[lease.TaskID] = &executor.GateCheckpoint{TaskID: lease.TaskID}
			w.checkpointStore = checkpoints
			provisioner := w.provisioner.(*wfMockProvisioner)
			if path == "name-only" {
				if err := os.MkdirAll(filepath.Join(provisioner.rootDir, ".weft"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(provisioner.rootDir, ".weft", "process.yaml"), []byte(modelPreflightWorkflow), 0600); err != nil {
					t.Fatal(err)
				}
				lease.Workflow.ProcessYAML = ""
				lease.Workflow.ProcessName = "model-preflight"
			}
			var err error
			if path == "run-once" || path == "redispatch" {
				config := RunOnceConfig{Reporter: source, Workflow: w, Provisioner: provisioner, EngineFactory: w.engineFactory, Gates: w.gateRunner, RunStates: physical, ExecutionSettingsVersion: 1, Checkpoints: checkpoints}
				_, err = NewRunOnceExecutor(config).RunOnce(t.Context(), RunInput{Lease: *lease, Authority: &ackWindowRenewer{}, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
			} else {
				err = w.RunWorkflow(t.Context(), lease)
			}
			t.Logf("path=%s outcome=%v reasons=%v provision=%d factory=%d visits=%v", path, err, source.reasons, provisioner.provisioned, *calls, state.s.StageVisits)
			var model *executor.StageModelRequiredError
			if !errors.As(err, &model) || model.ReasonCode() != executor.StageModelRequired || model.State != "compose" || model.Engine != "fixture" || model.Adapter != "codex" {
				t.Errorf("want typed model refusal, got %v", err)
			}
			var handled *executor.HandledRunError
			var refused *executor.TerminalReportError
			if path == "terminal-refused" {
				if !errors.As(err, &refused) || refused.Report != executor.TerminalReportFail {
					t.Errorf("lost refused Fail: %v", err)
				}
			} else if !errors.As(err, &handled) {
				t.Errorf("lost handled failure: %v", err)
			}
			if len(source.reasons) != 1 || !strings.HasPrefix(source.reasons[0], `STAGE_MODEL_REQUIRED: stage "compose"`) || len(source.completeCalls) != 0 || len(source.escalateCalls) != 0 {
				t.Errorf("not one typed Fail: %+v", source)
			}
			if checkpoints.saveCount != 0 || (path == "terminal-refused" && checkpoints.deleteCount != 0) || (path != "terminal-refused" && checkpoints.deleteCount != 1) {
				t.Errorf("checkpoint retention changed: saves=%d deletes=%d", checkpoints.saveCount, checkpoints.deleteCount)
			}
			wantProvision := 0
			if path == "name-only" {
				wantProvision = 1
			}
			if provisioner.provisioned != wantProvision || *calls != 0 || gates.calls != 0 || state.started || physical.writes != 0 || len(source.states) != 0 {
				t.Errorf("effects before refusal: provision=%d factory=%d gates=%d started=%v entries=%v", provisioner.provisioned, *calls, gates.calls, state.started, source.states)
			}
		})
	}
}

func TestWorkflowStageModelsResolvedControls(t *testing.T) {
	for _, source := range []string{"contract", "defaults", "stage", "non-native", "legacy", "flat"} {
		t.Run(source, func(t *testing.T) {
			w, lease, backend, _, calls, _ := preflightRunner(t, modelPreflightWorkflow, "compose")
			p := w.provisioner.(*wfMockProvisioner)
			lease.Contract.ExecutorDefaults["fixture"] = executor.ExecutorDefaults{Adapter: "codex"}
			switch source {
			case "contract":
				lease.Contract.Model = "selected"
			case "defaults":
				lease.Contract.ExecutorDefaults["fixture"] = executor.ExecutorDefaults{Adapter: "codex", Model: "frozen"}
			case "stage":
				lease.Workflow.ProcessYAML = strings.ReplaceAll(modelPreflightWorkflow, "execution: {}", "execution: {model: explicit}")
			case "non-native":
				lease.Contract.ExecutorDefaults["fixture"] = executor.ExecutorDefaults{Adapter: "fixture"}
			case "legacy", "flat":
				lease.Contract = executor.TaskContract{}
				lease.Workflow.ProcessYAML = strings.ReplaceAll(modelPreflightWorkflow, ", execution: {}", "")
			}
			var err error
			if source == "flat" {
				lease.Workflow = nil
				lease.LeaseTimeout = time.Minute
				_, err = NewRunOnceExecutor(RunOnceConfig{Reporter: backend, Provisioner: p, EngineFactory: w.engineFactory}).RunOnce(t.Context(), RunInput{Lease: *lease, Authority: &ackWindowRenewer{}, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
			} else {
				err = w.RunWorkflow(t.Context(), lease)
			}
			if err != nil || *calls != 1 || p.provisioned != 1 || len(backend.completeCalls) != 1 {
				t.Fatalf("valid run changed: err=%v factories=%d provision=%d complete=%v", err, *calls, p.provisioned, backend.completeCalls)
			}
		})
	}
}
