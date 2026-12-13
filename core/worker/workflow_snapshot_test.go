//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkflowSnapshotCheckpointAndAttemptArtifact(t *testing.T) {
	f := newSnapshotTemplateWorkspace(t)
	ws, err := f.provider.Provision(t.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.provider.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	store := newCPMockCheckpointStore()
	runner := NewWorkflowRunner(&trustBackend{}, nil, f.provider, nil)
	runner.SetCheckpointStore(store)
	for _, artifact := range []string{"first attempt", "replacement attempt"} {
		runner.lastWorkOutput = &gate.StageOutput{Data: artifact}
		input, err := runner.captureWorkflowGateInput(t.Context(), f.lease, ws)
		if err != nil || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil || input.Artifact != artifact {
			t.Fatalf("attempt envelope: %+v %v", input, err)
		}
		runner.saveWorkflowCheckpoint(t.Context(), f.lease, ws, nil, gate.StageOutput{Data: input}, 0, &gateSequencePlan{bindings: []WorkflowGateBinding{{Gate: "observation"}}})
		checkpoint := store.get(f.lease.TaskID)
		if checkpoint == nil {
			t.Fatal("checkpoint was not saved")
		}
		var restored WorkflowGateInput
		if err := json.Unmarshal(checkpoint.StageOutput, &restored); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(restored, input) {
			t.Fatalf("snapshot/artifact lost in saved checkpoint: %+v", restored)
		}
	}
	// The auto-gate producer uses the same capture path with the most recent work output.
	if store.saveCount != 2 {
		t.Fatalf("save count=%d", store.saveCount)
	}
}

type snapshotAttemptEngine struct{ attempts int }

func (e *snapshotAttemptEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.attempts++
	return gate.StageOutput{Data: fmt.Sprintf("attempt-%d", e.attempts)}, nil
}
func TestWorkflowSnapshotsAcrossSequencesRetriesAndAutoGates(t *testing.T) {
	for _, mode := range []string{"sequence", "revision", "auto_after_ungated_work"} {
		t.Run(mode, func(t *testing.T) {
			f := newSnapshotTemplateWorkspace(t)
			states := " - {name: work, executor_action: execute}\n - {name: done, terminal: true, terminal_kind: success}\n"
			edges := " - {from: work, to: [done]}\n"
			bindings := " - {transition: {from: work, to: done}, gate: observe, auto: true}\n"
			if mode == "sequence" {
				bindings += " - {transition: {from: work, to: done}, gate: second, auto: true}\n"
			}
			if mode == "auto_after_ungated_work" {
				states = " - {name: work, executor_action: execute}\n - {name: waiting}\n - {name: checking}\n - {name: done, terminal: true, terminal_kind: success}\n"
				edges = " - {from: work, to: [waiting]}\n - {from: waiting, to: [checking]}\n - {from: checking, to: [done]}\n"
				bindings = " - {transition: {from: checking, to: done}, gate: observe, auto: true}\n"
			}
			f.lease.Contract.RevisionBudget = 1
			f.lease.Workflow.ProcessYAML = "process: {name: snapshot-flow}\ninitial: work\nstates:\n" + states + "transitions:\n" + edges + "gates: {observe: {}, second: {}}\ngate_bindings:\n" + bindings
			engine := &snapshotAttemptEngine{}
			calls := 0
			var first *executor.WorkspaceGateSnapshot
			spy := &wfMockGateRunner{fn: func(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
				calls++
				input, ok := output.Data.(WorkflowGateInput)
				if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil || input.WorkspaceSnapshot.Dirty || input.Artifact != fmt.Sprintf("attempt-%d", engine.attempts) {
					t.Fatalf("lost current attempt/snapshot: %+v", output.Data)
				}
				if mode == "sequence" && first != nil && input.WorkspaceSnapshot != first {
					t.Fatal("sequence did not freeze one snapshot")
				}
				first = input.WorkspaceSnapshot
				if mode == "revision" && calls == 1 {
					return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "observation", Severity: "HIGH", Description: "retry"}}}, nil
				}
				return approveResult(names[0]), nil
			}}
			runner := NewWorkflowRunner(&trustBackend{}, func(string) (executor.RuntimeEngine, error) { return engine, nil }, f.provider, spy)
			if err := runner.RunWorkflow(withTrustFixtureGrant(t.Context(), f.lease), f.lease); err != nil {
				t.Fatal(err)
			}
			wantCalls := 2
			if mode == "auto_after_ungated_work" {
				wantCalls = 1
			}
			wantAttempts := 1
			if mode == "revision" {
				wantAttempts = 2
			}
			if calls != wantCalls || engine.attempts != wantAttempts {
				t.Fatalf("coverage calls=%d attempts=%d", calls, engine.attempts)
			}
		})
	}
}

// These envelope/attempt tests need real Git state, not a fresh provisioning
// exercise per row. Reuse the existing actual allocation template and independent
// relocated copies; production readiness/capture and Git cleanup still execute.
func newSnapshotTemplateWorkspace(t *testing.T) *trustWorkspace {
	t.Helper()
	provider := materializeContractProvider(t).(*contractCopyProvider)
	ref := executor.LeaseRef{Token: "snapshot-fixture", Generation: "1"}
	scoped, err := provider.ScopeManagedLease(ref, time.Second, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	lease := &executor.TaskLease{Run: fixtureRun(ref.Token, ref.Generation), TaskID: "snapshot-fixture", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RequiredEngine: "fixture", Contract: executor.TaskContract{RepoURL: provider.ws.RepoURL}, Workflow: &executor.WorkflowSpec{ProcessYAML: trustWorkflow}}
	return &trustWorkspace{repo: provider.ws.RepoURL, base: provider.record.BaseCommit, lease: lease, provider: scoped}
}
