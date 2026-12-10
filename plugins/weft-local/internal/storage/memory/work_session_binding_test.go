package memory

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestMergeWorkSessionMetadataParity(t *testing.T) {
	s := NewWorkSessionStore()
	ctx := context.Background()
	ws, err := s.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "a", TaskID: "t", RepoRoot: "root", ExecutionSource: "test", Metadata: map[string]string{"baseline": "keep"}})
	if err != nil {
		t.Fatal(err)
	}
	binder, ok := any(s).(interface {
		MergeWorkSessionMetadata(context.Context, string, map[string]string) error
	})
	if !ok {
		t.Fatal("memory store lacks active execution metadata binding")
	}
	m := map[string]string{"lease_execution_id": "run"}
	if err := binder.MergeWorkSessionMetadata(ctx, ws.ID, m); err != nil {
		t.Fatal(err)
	}
	m["lease_execution_id"] = "mutated"
	got, err := s.GetWorkSession(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Metadata["baseline"] != "keep" || got.Metadata["lease_execution_id"] != "run" {
		t.Fatal("metadata merge lost baseline or aliased input")
	}
	if _, err := s.EndWorkSession(ctx, ws.ID, model.EndWorkSession{Status: model.WorkSessionStatusRevoked}); err != nil {
		t.Fatal(err)
	}
	if err := binder.MergeWorkSessionMetadata(ctx, ws.ID, m); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("terminal metadata mutation admitted: %v", err)
	}
	if err := binder.MergeWorkSessionMetadata(ctx, "missing", m); !errors.Is(err, model.ErrNotFound) {
		t.Fatal(err)
	}
}
