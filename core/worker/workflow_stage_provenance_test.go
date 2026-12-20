package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// stageProvRunKey carries one run's run-state context to the test store so
// concurrent runs on one runner resolve to their own records.
type stageProvRunKey struct{}

// stageProvRunStore is a small concurrent-safe RunStateStore that routes each
// call by the run captured in the context. A single store therefore serves
// several runs on one runner without sharing run records.
type stageProvRunStore struct {
	mu     sync.Mutex
	states map[string]*executor.RunState
}

func newStageProvRunStore() *stageProvRunStore {
	return &stageProvRunStore{states: map[string]*executor.RunState{}}
}

func stageProvContext(lease *executor.TaskLease) executor.RunStateContext {
	return executor.RunStateContext{
		Run:         lease.Run,
		ExecutionID: lease.ExecutionID,
		ScopeID:     "scope",
		AuthorRef:   "author",
		Subject:     executor.RunStateSubject{TaskRef: lease.TaskID, Owner: "owner", Store: "store"},
		Workflow:    executor.RunStateWorkflow{SHA256: "sha"},
	}
}

func (s *stageProvRunStore) ExecutionContext(ctx context.Context) (executor.RunStateContext, error) {
	c, ok := ctx.Value(stageProvRunKey{}).(executor.RunStateContext)
	if !ok {
		return executor.RunStateContext{}, errors.New("stage provenance test store: missing run context")
	}
	return c, nil
}

func (s *stageProvRunStore) Load(_ context.Context, runID string) (executor.RunState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[runID]
	if !ok {
		return executor.RunState{}, executor.ErrRunStateNotFound
	}
	return stageProvCloneRunState(*state), nil
}

func (s *stageProvRunStore) Apply(ctx context.Context, revision uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	c, ok := ctx.Value(stageProvRunKey{}).(executor.RunStateContext)
	if !ok {
		return executor.RunStateReceipt{}, errors.New("stage provenance test store: missing run context")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[c.Run.RunID]
	if !ok {
		state = &executor.RunState{RunID: c.Run.RunID, Context: c}
		s.states[c.Run.RunID] = state
	}
	state.Revision = revision + 1
	switch m.Kind {
	case "begin_visit":
		state.StageVisits = append(state.StageVisits, executor.RunStateVisit{
			Number: uint64(len(state.StageVisits) + 1), Stage: m.Stage, ActorRef: m.ActorRef, Status: "in_flight",
		})
	case "complete_visit":
		if len(state.StageVisits) > 0 {
			state.StageVisits[len(state.StageVisits)-1].Status = "complete"
		}
	}
	return executor.RunStateReceipt{RunID: state.RunID, Revision: state.Revision}, nil
}

func (s *stageProvRunStore) Lookup(context.Context, executor.ScopeTask) ([]executor.RunState, error) {
	return nil, nil
}

func (s *stageProvRunStore) Import(context.Context, executor.ImportRequest) (executor.RunStateReceipt, error) {
	return executor.RunStateReceipt{}, errors.New("stage provenance test store: import not expected")
}

func stageProvCloneRunState(state executor.RunState) executor.RunState {
	state.StageVisits = slices.Clone(state.StageVisits)
	state.ImportedOutputs = slices.Clone(state.ImportedOutputs)
	state.AffinitySessions = maps.Clone(state.AffinitySessions)
	return state
}

// stageProvEngine is stateless, so concurrent runs on one runner share nothing
// through the engine factory.
type stageProvEngine struct{}

func (stageProvEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Data: "ok"}, nil
}

func stageProvProcess(stage, engine, model string) string {
	return fmt.Sprintf(`process: {name: opaque}
initial: %[1]s
states:
 - {name: %[1]s, executor_action: compose, execution: {engine: %[2]s, model: %[3]s}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: %[1]s, to: [done]}
`, stage, engine, model)
}

func stageProvLease(runID, stage, engine, model string) *executor.TaskLease {
	run := executor.RunBinding{RunID: runID, Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "adhoc", Lease: executor.LeaseRef{Token: "token-" + runID, Generation: "generation"}}
	return &executor.TaskLease{
		Run: run, TaskID: "task", ExecutionID: "executor", LeaseToken: "token-" + runID, LeaseGeneration: "generation",
		RequiredEngine: "leased", TaskSpec: json.RawMessage(`{"task":{}}`),
		Workflow: &executor.WorkflowSpec{ProcessYAML: stageProvProcess(stage, engine, model), StartState: stage, TargetState: "done"},
		Contract: executor.TaskContract{
			ExecutionSettingsVersion: executor.ExecutionSettingsVersion,
			Model:                    "leased-model",
			ExecutorOptions:          map[string]string{"effort": "leased"},
			ExecutorDefaults: executor.ExecutionSettingsSnapshot{
				"leased": {Adapter: "fixture"},
				engine:   {Adapter: "fixture"},
			},
		},
	}
}

func newStageProvRunner(t *testing.T, store executor.RunStateStore) *WorkflowRunner {
	t.Helper()
	w := NewWorkflowRunner(&wfMockBackend{}, func(string) (executor.RuntimeEngine, error) { return stageProvEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil)
	w.executionSettingsVersion = executor.ExecutionSettingsVersion
	w.runStates = store
	return w
}

// stageProvRun executes one run and returns the provenance log the run
// reported. It is the seam the tests read; the log must belong to this run
// alone.
func stageProvRun(w *WorkflowRunner, lease *executor.TaskLease) (*stageProvenanceLog, error) {
	ctx := context.WithValue(context.Background(), stageProvRunKey{}, stageProvContext(lease))
	return w.runWithFinalizer(ctx, lease, w.newFinalizer(ctx, lease))
}

// TestStageProvenanceLogIsPerRun runs two sequential acquisitions on one
// runner with different stage settings. Each run's reported provenance must
// contain only its own stages, not the earlier run's.
func TestStageProvenanceLogIsPerRun(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	w := newStageProvRunner(t, newStageProvRunStore())
	cases := []struct {
		runID, stage, engine, model string
	}{
		{"run-one", "stage-alpha", "alpha", "alpha-model"},
		{"run-two", "stage-beta", "beta", "beta-model"},
	}
	for i, tc := range cases {
		log, err := stageProvRun(w, stageProvLease(tc.runID, tc.stage, tc.engine, tc.model))
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		got := log.snapshot()
		if len(got) != 1 || got[0].Stage != tc.stage || got[0].Engine != tc.engine || got[0].Model != tc.model {
			t.Fatalf("run %d provenance = %+v, want only %s/%s", i, got, tc.stage, tc.engine)
		}
	}
}

// TestStageProvenanceConcurrentRunsDoNotShareLog runs two acquisitions on one
// runner at the same time. Run with -race: the per-run logs must not race or
// carry the other run's stages.
func TestStageProvenanceConcurrentRunsDoNotShareLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	w := newStageProvRunner(t, newStageProvRunStore())
	leases := []*executor.TaskLease{
		stageProvLease("run-one", "stage-alpha", "alpha", "alpha-model"),
		stageProvLease("run-two", "stage-beta", "beta", "beta-model"),
	}
	stages := []string{"stage-alpha", "stage-beta"}
	engines := []string{"alpha", "beta"}
	logs := make([]*stageProvenanceLog, len(leases))
	errs := make([]error, len(leases))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range leases {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			logs[i], errs[i] = stageProvRun(w, leases[i])
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range leases {
		if errs[i] != nil {
			t.Fatalf("run %d: %v", i, errs[i])
		}
		got := logs[i].snapshot()
		if len(got) != 1 || got[0].Stage != stages[i] || got[0].Engine != engines[i] {
			t.Fatalf("run %d provenance = %+v, want only %s/%s", i, got, stages[i], engines[i])
		}
	}
}
