package sqlite

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestCheckpointExecutionIdentityRoundTrip(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	var cp executor.GateCheckpoint
	if err := json.Unmarshal([]byte(`{"task_id":"task","lease_token":"token","execution_id":"execution-original","required_engine":"engine","model":"model","created_at":"2026-10-03T00:00:00Z","expires_at":"2026-10-04T00:00:00Z"}`), &cp); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCheckpoint(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadCheckpoint(t.Context(), cp.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListCheckpoints(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 {
		t.Fatalf("list checkpoints: %d", len(listed))
	}
	for _, got := range []executor.GateCheckpoint{*loaded, listed[0]} {
		wire, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(wire, &fields); err != nil {
			t.Fatal(err)
		}
		if fields["execution_id"] != "execution-original" {
			t.Fatalf("SQL checkpoint lost execution identity: %s", wire)
		}
		if got.RequiredEngine != "engine" || got.Model != "model" {
			t.Fatal("SQL checkpoint lost predecessor engine/model")
		}
	}
}
