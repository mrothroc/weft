package sqlite

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestWorkSessionLossClosurePreservesMetadata(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	ws, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{AgentID: "worker", TaskID: "task", RepoRoot: "/root", Metadata: map[string]string{"baseline": "original"}})
	if err != nil {
		t.Fatal(err)
	}
	var closure model.EndWorkSession
	if err := json.Unmarshal([]byte(`{"Status":"revoked","Metadata":{"execution_id":"run-original","lease_loss_reason":"owner_mismatch"}}`), &closure); err != nil {
		t.Fatal(err)
	}
	ended, err := s.EndWorkSession(t.Context(), ws.ID, closure)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Metadata["baseline"] != "original" || ended.Metadata["execution_id"] != "run-original" || ended.Metadata["lease_loss_reason"] != "owner_mismatch" {
		t.Fatalf("loss closure metadata lost: %v", ended.Metadata)
	}
	ended.Metadata["execution_id"] = "tampered"
	stored, err := s.GetWorkSession(t.Context(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Metadata["execution_id"] != "run-original" {
		t.Fatal("caller can mutate stored closure metadata")
	}
}
