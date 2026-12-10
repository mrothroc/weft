package sqlite

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// TestCheckpoint_EngineModelRoundTrip pins that the engine and model a run was
// dispatched on survive a checkpoint: the resume path escalates from a reloaded
// checkpoint, and a redispatch of that escalation must name the same engine, so
// losing these two columns would enqueue a row no worker can lease.
func TestCheckpoint_EngineModelRoundTrip(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	cp := executor.GateCheckpoint{
		TaskID:         "task-engine",
		LeaseToken:     "lease-engine",
		WorkspacePath:  "/ws/task-engine",
		PassedGates:    nil,
		StageOutput:    json.RawMessage(`{}`),
		CreatedAt:      now,
		ExpiresAt:      now.Add(time.Hour),
		RequiredEngine: "codex",
		Model:          "gpt-5",
	}
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	loaded, err := store.LoadCheckpoint(ctx, "task-engine")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if loaded.RequiredEngine != "codex" {
		t.Fatalf("LoadCheckpoint RequiredEngine = %q, want %q", loaded.RequiredEngine, "codex")
	}
	if loaded.Model != "gpt-5" {
		t.Fatalf("LoadCheckpoint Model = %q, want %q", loaded.Model, "gpt-5")
	}

	listed, err := store.ListCheckpoints(ctx)
	if err != nil {
		t.Fatalf("ListCheckpoints: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("ListCheckpoints returned %d rows, want 1", len(listed))
	}
	if listed[0].RequiredEngine != "codex" || listed[0].Model != "gpt-5" {
		t.Fatalf("ListCheckpoints engine/model = %q/%q, want codex/gpt-5",
			listed[0].RequiredEngine, listed[0].Model)
	}
}

// TestCheckpoint_EngineModelDefaultEmpty covers a checkpoint persisted before
// the columns existed: the store reads them as the empty string, not NULL, and
// the empty engine is exactly what makes the redispatch refuse rather than
// guess.
func TestCheckpoint_EngineModelDefaultEmpty(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	if err := store.SaveCheckpoint(ctx, executor.GateCheckpoint{
		TaskID:        "task-no-engine",
		LeaseToken:    "lease-no-engine",
		WorkspacePath: "/ws/task-no-engine",
		StageOutput:   json.RawMessage(`{}`),
		CreatedAt:     now,
		ExpiresAt:     now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	loaded, err := store.LoadCheckpoint(ctx, "task-no-engine")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if loaded.RequiredEngine != "" || loaded.Model != "" {
		t.Fatalf("engine/model = %q/%q, want empty for a checkpoint saved without them",
			loaded.RequiredEngine, loaded.Model)
	}
}
