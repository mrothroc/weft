//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// A spy is appropriate here: missing allocation evidence must stop before any
// evaluator is called. The plugin gate verdict tests use the real handlers.
type snapshotRecoveryGateSpy struct {
	calls int
}

func (s *snapshotRecoveryGateSpy) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	s.calls++
	return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{GateName: "observation", Passed: true}}}, nil
}

func TestManagedGateProducerMissingSnapshotRecovers(t *testing.T) {
	for _, mode := range []string{"workflow", "flat"} {
		t.Run(mode+"_lost_allocation_identity", func(t *testing.T) {
			runMissingSnapshotProducer(t, mode)
		})
	}
	t.Run("flat_missing_managed_wrapper", func(t *testing.T) {
		f := newTrustWorkspace(t, true)
		spy := &snapshotRecoveryGateSpy{}
		backend := &trustBackend{}
		factory := func(string) (executor.RuntimeEngine, error) { return &trustEngine{}, nil }
		loop := &WorkerLoop{gateRunner: spy, workflowRunner: NewWorkflowRunner(backend, factory, f.provider, spy)}
		_, err := loop.runtimeGateRunner(f.lease).RunGates(t.Context(), []string{"observation"}, gate.StageOutput{})
		var recovery *executor.WorkspaceResultRecoveryError
		if !errors.As(err, &recovery) || spy.calls != 0 {
			t.Errorf("managed flat constructor silently selected bare-runner fallback: err=%v evaluator_calls=%d", err, spy.calls)
		}
	})
}

func runMissingSnapshotProducer(t *testing.T, mode string) {
	t.Helper()
	f := newTrustWorkspace(t, true)
	f.lease.Workflow.ProcessYAML = trustWorkflow + `gates: {observation: {}}
gate_bindings:
 - {transition: {from: working, to: delivered}, gate: observation, auto: true}
`
	backend := &trustBackend{}
	spy := &snapshotRecoveryGateSpy{}
	store := newCPMockCheckpointStore()
	boundWorkspace := &leaseWorkspaceProvisioner{}
	fault := newManagedIdentityFault(f.provider)
	var workspace *executor.Workspace
	var identity *executor.ManagedWorkspaceIdentity
	var checkpoint executor.GateCheckpoint
	engine := &trustEngine{run: func(ws *executor.Workspace) {
		workspace, identity = ws, ws.ManagedIdentity
		checkpoint = executor.GateCheckpoint{
			TaskID: f.lease.TaskID, LeaseToken: f.lease.LeaseToken, LeaseGeneration: f.lease.LeaseGeneration,
			WorkspacePath: ws.RootDir, RequiredEngine: f.lease.RequiredEngine,
			StageOutput: json.RawMessage(`"previous acknowledged output"`), GateNames: []string{"observation"},
			CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
		}
		// Seed existing recovery evidence; the runner must neither overwrite nor delete it.
		store.checkpoints[f.lease.TaskID] = &checkpoint
		boundWorkspace.workspace = ws
		// Fault after admission; the producer still knows this run is managed.
		fault.HideIdentity(ws)
	}}
	t.Cleanup(func() {
		if workspace != nil {
			fault.RestoreIdentity(workspace, identity)
			if _, err := os.Stat(workspace.RootDir); err == nil {
				if err := f.provider.Cleanup(context.Background(), workspace); err != nil {
					t.Errorf("cleanup disposable fixture: %v", err)
				}
			}
		}
	})
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	workflow := NewWorkflowRunner(backend, factory, fault, spy)
	var runErr error
	if mode == "workflow" {
		workflow.SetCheckpointStore(store)
		runErr = workflow.RunWorkflow(withTrustFixtureGrant(t.Context(), f.lease), f.lease)
	} else {
		f.lease.Workflow = nil
		f.lease.Contract.GateNames = []string{"observation"}
		loop := &WorkerLoop{gateRunner: spy, workflowRunner: workflow, leaseWorkspace: boundWorkspace}
		runner := executor.NewRunnerRuntime(*f.lease, fault, engine, loop.runtimeGateRunner(f.lease), backend)
		runner.SetCheckpointStore(store)
		runErr = runner.Run(withTrustFixtureGrant(t.Context(), f.lease))
	}
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(runErr, &recovery) {
		t.Errorf("managed producer missing snapshot did not enter recovery: err=%v evaluator_calls=%d", runErr, spy.calls)
	}
	if spy.calls != 0 || len(backend.auditRecords) != 0 {
		t.Errorf("snapshot recovery invoked evaluator or fabricated audit: evaluator_calls=%d audits=%d", spy.calls, len(backend.auditRecords))
	}
	if len(backend.results) != 0 || len(backend.reasons) != 0 || len(backend.escalateCalls) != 0 || trustHasState(backend.states, "delivered") {
		t.Errorf("snapshot recovery admitted terminal/success effects: complete=%d fail=%d escalate=%d states=%v", len(backend.results), len(backend.reasons), len(backend.escalateCalls), backend.states)
	}
	if !reflect.DeepEqual(store.get(f.lease.TaskID), &checkpoint) || store.saveCount != 0 || store.deleteCount != 0 {
		t.Errorf("snapshot recovery changed existing checkpoint: saves=%d deletes=%d checkpoint_present=%t", store.saveCount, store.deleteCount, store.get(f.lease.TaskID) != nil)
	}
	if workspace == nil {
		t.Fatal("engine fixture never received its allocated workspace")
	}
	if _, err := os.Stat(workspace.RootDir); err != nil {
		t.Errorf("managed snapshot recovery discarded workspace: %v", err)
	}
}
