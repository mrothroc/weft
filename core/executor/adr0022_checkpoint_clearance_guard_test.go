package executor

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

type adr0022RunStates struct {
	state   RunState
	applied []RunStateMutation
	imports int
}

func (s *adr0022RunStates) ExecutionContext(context.Context) (RunStateContext, error) {
	return s.state.Context, nil
}
func (s *adr0022RunStates) Load(_ context.Context, runID string) (RunState, error) {
	if runID != s.state.RunID {
		return RunState{}, ErrRunStateNotFound
	}
	return s.state, nil
}
func (s *adr0022RunStates) Apply(_ context.Context, revision uint64, mutation RunStateMutation) (RunStateReceipt, error) {
	s.applied = append(s.applied, mutation)
	if revision != s.state.Revision {
		return RunStateReceipt{}, errors.New("stale run-state revision")
	}
	s.state.Revision++
	return RunStateReceipt{RunID: s.state.RunID, Revision: s.state.Revision, Digest: RunStateMutationDigest(revision, mutation)}, nil
}
func (s *adr0022RunStates) Lookup(context.Context, ScopeTask) ([]RunState, error) {
	return nil, errors.New("lookup not expected")
}
func (s *adr0022RunStates) Import(context.Context, ImportRequest) (RunStateReceipt, error) {
	s.imports++
	return RunStateReceipt{}, errors.New("import not expected")
}

type adr0022Checkpoints struct {
	CheckpointStore
	saved   map[string]GateCheckpoint
	deletes int
}

func (s *adr0022Checkpoints) DeleteCheckpoint(_ context.Context, taskID string) error {
	s.deletes++
	delete(s.saved, taskID)
	return nil
}

func sameRunStateRecord(a, b RunState) (bool, error) {
	// Context equality also covers the run binding and session directory omitted from JSON.
	if !a.Context.Equal(b.Context) {
		return false, nil
	}
	aJSON, err := canonicalRunJSON(a)
	if err != nil {
		return false, err
	}
	bJSON, err := canonicalRunJSON(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(aJSON, bJSON), nil
}

// TestADR0022ContinuityOutlivesCheckpointClearance pins "Retain closed run
// records ... beyond ... gate-checkpoint clearance". Clearing a task's gate
// checkpoint through the run's event sink, the way the finalizer does, removes
// the checkpoint and performs no run-state write of any kind: the record, its
// revision and its affinity session are untouched, and the next stage can
// still mutate the record at the revision it held before the clearance.
func TestADR0022ContinuityOutlivesCheckpointClearance(t *testing.T) {
	binding := eventTestBinding()
	binding.TaskID = "task"
	session := AffinitySession{Engine: "native", SessionID: "author-session", Principal: "author", PortabilityScope: "scope"}
	before := RunState{SchemaVersion: 1, RunID: binding.Run.RunID, Revision: 3, AffinitySessions: map[string]AffinitySession{"alpha": session}, StageVisits: []RunStateVisit{{Stage: "alpha", Status: "complete"}}}
	states := &adr0022RunStates{state: before}
	checkpoints := &adr0022Checkpoints{saved: map[string]GateCheckpoint{"task": {TaskID: "task"}}}
	sink := NewLegacyEventSink(binding, LegacyEventPorts{RunStates: states, Checkpoints: checkpoints})
	events, err := NewRunEventSession(binding, sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithLeaseBinding(t.Context(), binding)

	if !DeleteCheckpointMetered(ctx, NewSinkCheckpointStore(events, checkpoints), "task") {
		t.Fatalf("checkpoint clearance was not acknowledged: %v", events.Failures())
	}
	if _, kept := checkpoints.saved["task"]; kept || checkpoints.deletes != 1 {
		t.Fatalf("checkpoint not cleared exactly once: kept=%t deletes=%d", kept, checkpoints.deletes)
	}
	if len(states.applied) != 0 || states.imports != 0 {
		t.Fatalf("checkpoint clearance wrote the run state: mutations=%+v imports=%d", states.applied, states.imports)
	}
	after, err := states.Load(ctx, binding.Run.RunID)
	var same bool
	if err == nil {
		same, err = sameRunStateRecord(after, before)
	}
	if err != nil || !same {
		t.Fatalf("run state changed across checkpoint clearance: err=%v\nbefore=%+v\nafter=%+v", err, before, after)
	}

	// The retained record is still the live continuity source.
	receipt, err := NewSinkRunStateStore(events, states).Apply(ctx, before.Revision, RunStateMutation{Kind: "begin_visit", Stage: "beta", Anchor: "alpha", SelectedEngine: "native", Mode: "engine"})
	if err != nil || receipt.Revision != before.Revision+1 {
		t.Fatalf("continuity unusable after checkpoint clearance: receipt=%+v err=%v", receipt, err)
	}
	if got := states.state.AffinitySessions["alpha"]; got != session {
		t.Fatalf("affinity session lost: %+v", got)
	}
}
