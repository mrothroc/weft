package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// Pool and ad hoc share one admission rule: a declared workflow needs the v1
// settings contract on the lease and the runtime's support for it; either
// missing refuses before acquisition effects. A supported pool lease is admitted
// and reaches the later capability checks instead.
func TestPoolExecutionRefusedBeforeRunEffects(t *testing.T) {
	workflow := &executor.WorkflowSpec{ProcessYAML: "process: {name: opaque}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: {}\n"}
	for _, tc := range []struct {
		name            string
		contract, serve int
		refused         bool
	}{{"unversioned lease", 0, executor.ExecutionSettingsVersion, true}, {"unserved runtime", executor.ExecutionSettingsVersion, 0, true}, {"supported", executor.ExecutionSettingsVersion, executor.ExecutionSettingsVersion, false}} {
		t.Run(tc.name, func(t *testing.T) {
			lease := executor.TaskLease{Run: fixtureRun("token", "generation"), Workflow: workflow, Contract: executor.TaskContract{ExecutionSettingsVersion: tc.contract}}
			_, err := NewRunOnceExecutor(RunOnceConfig{RunStates: failingRunStateStore{}, ExecutionSettingsVersion: tc.serve}).RunOnce(t.Context(), RunInput{Lease: lease, RenewalCadence: time.Second, NextSequence: 1})
			var refusal *executor.ExecutionPlacementError
			refused := errors.As(err, &refusal)
			if refused != tc.refused || refused && refusal.Reason != executor.ExecutionContractUnsupported {
				t.Fatalf("pool admission: refused=%v want %v: %v", refused, tc.refused, err)
			}
			var admission *RunAdmissionError
			if !errors.As(err, &admission) {
				t.Fatalf("admission outcome lost its classification: %v", err)
			}
		})
	}
}

func TestAdhocExecutionCapabilityRequired(t *testing.T) {
	for _, placement := range []string{"adhoc", "pool"} {
		lease := executor.TaskLease{Run: executor.RunBinding{Placement: placement}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorOptions: map[string]string{"effort": "high"}}}
		_, err := NewRunOnceExecutor(RunOnceConfig{}).RunOnce(t.Context(), RunInput{Lease: lease})
		var refusal *executor.ExecutionPlacementError
		if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported {
			t.Fatalf("%s: unavailable runtime capability was not refused: %v", placement, err)
		}
	}
}

func TestExecutionRefusalReleasesAndDeclinesGrant(t *testing.T) {
	for _, adopted := range []bool{false, true} {
		name := "standalone"
		if adopted {
			name = "adopted"
		}
		t.Run(name, func(t *testing.T) {
			authority := &admissionDeclineProbe{}
			released := 0
			lease := executor.TaskLease{Run: fixtureRun("grant", "generation"), TaskID: "fixture", ExecutionID: "execution", LeaseToken: "grant", LeaseGeneration: "generation", Contract: executor.TaskContract{ExecutionSettingsVersion: 1}}
			input := RunInput{Lease: lease, Authority: authority, Release: func() { released++ }}
			var loop *WorkerLoop
			if adopted {
				loop = NewWorkerLoop(authority, &wfMockBackend{}, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
				captured, handle, err := loop.captureExecution(t.Context(), &lease, input.Release)
				if err != nil {
					t.Fatal(err)
				}
				defer loop.retireExecution(handle)
				input.Lease = *captured
				input.handle = handle
			}
			_, err := NewRunOnceExecutor(RunOnceConfig{}).RunOnce(t.Context(), input)
			var admission *RunAdmissionError
			var refusal *executor.ExecutionPlacementError
			if !errors.As(err, &admission) || !errors.As(err, &refusal) {
				t.Errorf("refusal did not retain admission classification: %v", err)
			}
			if adopted {
				if released != 0 {
					t.Fatal("refusal retired the caller-owned handle")
				}
				loop.retireExecution(input.handle)
			}
			if released != 1 || authority.declines.Load() != 1 {
				t.Fatalf("refused acquisition leaked: releases=%d declines=%d", released, authority.declines.Load())
			}
		})
	}
}

type failingRunStateStore struct{ executor.RunStateStore }

func (failingRunStateStore) Apply(context.Context, uint64, executor.RunStateMutation) (executor.RunStateReceipt, error) {
	return executor.RunStateReceipt{}, errors.New("persistence uncertain")
}
func TestRunStateFailureSuppressesDependentEffects(t *testing.T) {
	lease := executor.TaskLease{Run: fixtureRun("grant", "generation"), TaskID: "fixture", ExecutionID: "execution", LeaseToken: "grant", LeaseGeneration: "generation"}
	loop := NewWorkerLoop(&admissionDeclineProbe{}, &wfMockBackend{}, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	_, h, err := loop.captureExecution(t.Context(), &lease, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loop.retireExecution(h)
	d, err := bindRunReporting(RunOnceConfig{RunStates: failingRunStateStore{}}, h, nil, 1, "observational")
	if err != nil {
		t.Fatal(err)
	}
	if d.runStates == nil {
		t.Fatal("direct state capability erased")
	}
	_, err = d.runStates.Apply(h.Context(), 0, executor.RunStateMutation{Kind: "init"})
	var recovery *executor.RunStateRecoveryError
	if !errors.As(err, &recovery) {
		t.Fatal(err)
	}
	called := false
	factory := guardRunEngineFactory(func(string) (executor.RuntimeEngine, error) { called = true; return nil, nil }, h, d.session)
	if _, err = factory("opaque"); err == nil || called {
		t.Fatal("engine ran after persistence failure", err)
	}
}
