//go:build unix

package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestPoolPerAcquisitionCapabilityFactory(t *testing.T) {
	const count = 12
	expected := errors.New("capability factory stopped before effects")
	var calls, engines atomic.Int32
	runner := NewRunOnceExecutor(RunOnceConfig{Reporter: &wfMockBackend{}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
		engines.Add(1)
		return nil, errors.New("engine forbidden")
	}, CapabilityFactory: func(ctx context.Context, lease executor.TaskLease) (RunExecutionCapabilities, error) {
		calls.Add(1)
		b, ok := executor.LeaseBindingFromContext(ctx)
		if !ok || !b.Run.Equal(lease.Run) || b.ExecutionID != lease.ExecutionID || b.TaskID != lease.TaskID {
			return RunExecutionCapabilities{}, errors.New("factory lost captured acquisition")
		}
		return RunExecutionCapabilities{}, expected
	}})
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token := fmt.Sprintf("factory-%d", i)
			lease := executor.TaskLease{Run: fixtureRun(token, "epoch"), LeaseToken: token, LeaseGeneration: "epoch", TaskID: token, ExecutionID: token, LeaseTimeout: time.Minute}
			authority := &ackWindowRenewer{}
			_, err := runner.RunOnce(t.Context(), RunInput{Lease: lease, Authority: authority, RenewalCadence: time.Second, NextSequence: 1})
			if !errors.Is(err, expected) || authority.calls.Load() != 1 {
				t.Errorf("factory ordering/acquisition: err=%v renewals=%d", err, authority.calls.Load())
			}
		}()
	}
	wg.Wait()
	if calls.Load() != count || engines.Load() != 0 {
		t.Fatalf("per-acquisition factory calls=%d engines=%d", calls.Load(), engines.Load())
	}
}
func TestPoolLoopForwardsCapabilityFactory(t *testing.T) {
	loop := NewWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	loop.SetRunCapabilityFactory(func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error) {
		return RunExecutionCapabilities{}, nil
	})
	if loop.runOnceExecutor().config.CapabilityFactory == nil {
		t.Fatal("pool projection dropped per-acquisition capability factory")
	}
}

// isolatedRunState is one acquisition's RunState port; it records any write
// made under another acquisition's binding.
type isolatedRunState struct {
	artifactRunState
	mu      sync.Mutex
	foreign int
	writes  int
}

func (s *isolatedRunState) Load(ctx context.Context, id string) (executor.RunState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.artifactRunState.Load(ctx, id)
}
func (s *isolatedRunState) Apply(ctx context.Context, revision uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := executor.LeaseBindingFromContext(ctx); !ok || !b.Run.Equal(s.c.Run) {
		s.foreign++
	}
	s.writes++
	if _, err := s.artifactRunState.Apply(ctx, revision, m); err != nil {
		return executor.RunStateReceipt{}, err
	}
	return executor.RunStateReceipt{RunID: s.c.Run.RunID, Revision: revision + 1, Digest: executor.RunStateMutationDigest(revision, m)}, nil
}

// TestPoolPerAcquisitionCompositionIsolation: two pool acquisitions run
// concurrently through one executor. Both attach their capabilities before
// either proceeds, so a shared mutable slot would cross-wire them; each run's
// visits must land only in its own RunState port.
func TestPoolPerAcquisitionCompositionIsolation(t *testing.T) {
	raw := "process: {name: opaque}\ninitial: work\nstates:\n - {name: work, executor_action: compose, execution: {}}\n - {name: done, terminal: true, terminal_kind: success}\ntransitions:\n - {from: work, to: [done]}\n"
	contract := executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}
	var attached sync.WaitGroup
	attached.Add(2)
	var mu sync.Mutex
	stores := map[string]*isolatedRunState{}
	runner := NewRunOnceExecutor(RunOnceConfig{Reporter: &wfMockBackend{}, Provisioner: &wfMockProvisioner{rootDir: t.TempDir()}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
		return &artifactRunEngine{returned: new(bool)}, nil
	}, CapabilityFactory: func(ctx context.Context, lease executor.TaskLease) (RunExecutionCapabilities, error) {
		store := &isolatedRunState{artifactRunState: artifactRunState{c: executor.RunStateContext{Run: lease.Run, ExecutionID: lease.ExecutionID, AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: lease.TaskID}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}}
		mu.Lock()
		stores[lease.Run.RunID] = store
		mu.Unlock()
		attached.Done()
		attached.Wait()
		return RunExecutionCapabilities{RunStates: store, ExecutionSettingsVersion: executor.ExecutionSettingsVersion}, nil
	}})
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token := fmt.Sprintf("isolation-%d", i)
			lease := executor.TaskLease{Run: fixtureRun(token, "epoch"), LeaseToken: token, LeaseGeneration: "epoch", TaskID: token, ExecutionID: token, RequiredEngine: "fixture", LeaseTimeout: time.Minute, TaskSpec: []byte(`{"task":{}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: raw}, Contract: contract}
			if _, err := runner.RunOnce(t.Context(), RunInput{Lease: lease, Authority: &ackWindowRenewer{}, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"}); err != nil {
				t.Errorf("acquisition %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if len(stores) != 2 {
		t.Fatalf("factory calls per acquisition: %d", len(stores))
	}
	for run, store := range stores {
		if store.foreign != 0 || store.writes == 0 || len(store.s.StageVisits) != 1 || store.s.StageVisits[0].Status != "complete" {
			t.Fatalf("run %s port: writes=%d foreign=%d visits=%+v", run, store.writes, store.foreign, store.s.StageVisits)
		}
	}
}
