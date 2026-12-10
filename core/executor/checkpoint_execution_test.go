package executor

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/gate"
)

func TestRuntimeCheckpointsCarryExecutionIdentity(t *testing.T) {
	var lease TaskLease
	if err := json.Unmarshal([]byte(`{"task_id":"task","lease_token":"token","execution_id":"execution-original","required_engine":"engine","contract":{"model":"model"}}`), &lease); err != nil {
		t.Fatal(err)
	}
	for _, retry := range []bool{false, true} {
		store := newMockCheckpointStore()
		r := NewRunnerRuntime(lease, nil, nil, nil, nil)
		r.SetCheckpointStore(store)
		if retry {
			r.saveGateRetryCheckpoint(t.Context(), gate.StageOutput{}, 1)
		} else {
			r.saveCheckpoint(t.Context(), gate.StageOutput{})
		}
		cp, err := store.LoadCheckpoint(t.Context(), "task")
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(cp)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(wire, &fields); err != nil {
			t.Fatal(err)
		}
		if fields["execution_id"] != "execution-original" {
			t.Fatalf("checkpoint lost execution identity (retry=%v): %s", retry, wire)
		}
		if cp.RequiredEngine != "engine" || cp.Model != "model" {
			t.Fatal("checkpoint lost predecessor engine/model")
		}
	}
}
