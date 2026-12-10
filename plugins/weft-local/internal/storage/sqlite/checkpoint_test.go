package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestCheckpoint_SaveLoadRoundTrip(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	expires := now.Add(30 * time.Minute)

	cp := executor.GateCheckpoint{
		TaskID:        "task-abc123",
		LeaseToken:    "lease-xyz789",
		WorkspacePath: "/tmp/workspace/task-abc123",
		PassedGates: []gate.GateResult{
			{
				Passed:   true,
				GateName: "design-gate",
			},
			{
				Passed:   false,
				GateName: "code-gate",
				Violations: []gate.Violation{
					{
						Type:        "completeness",
						Description: "Missing error handling",
						Severity:    "high",
						// ActionClass was moved off Violation onto
						// gate.GateResult.Annotations (in-process only,
						// json:"-"). Checkpoint payload is JSON, so
						// annotations are intentionally NOT persisted
						// — re-evaluating the gate on resume regenerates
						// policy from the source review.Finding.ActionClass.
					},
				},
				EliminationSet: true,
			},
		},
		StageOutput: json.RawMessage(`{"stage":"build","files":["main.go"]}`),
		RetryCount:  3,
		CreatedAt:   now,
		ExpiresAt:   expires,
	}

	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	loaded, err := store.LoadCheckpoint(ctx, "task-abc123")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}

	if loaded.TaskID != cp.TaskID {
		t.Fatalf("TaskID = %q, want %q", loaded.TaskID, cp.TaskID)
	}
	if loaded.LeaseToken != cp.LeaseToken {
		t.Fatalf("LeaseToken = %q, want %q", loaded.LeaseToken, cp.LeaseToken)
	}
	if loaded.WorkspacePath != cp.WorkspacePath {
		t.Fatalf("WorkspacePath = %q, want %q", loaded.WorkspacePath, cp.WorkspacePath)
	}
	if loaded.RetryCount != cp.RetryCount {
		t.Fatalf("RetryCount = %d, want %d", loaded.RetryCount, cp.RetryCount)
	}
	if !loaded.CreatedAt.Equal(cp.CreatedAt) {
		t.Fatalf("CreatedAt = %v, want %v", loaded.CreatedAt, cp.CreatedAt)
	}
	if !loaded.ExpiresAt.Equal(cp.ExpiresAt) {
		t.Fatalf("ExpiresAt = %v, want %v", loaded.ExpiresAt, cp.ExpiresAt)
	}

	// Verify PassedGates round-trip
	if len(loaded.PassedGates) != 2 {
		t.Fatalf("PassedGates len = %d, want 2", len(loaded.PassedGates))
	}
	if loaded.PassedGates[0].GateName != "design-gate" {
		t.Fatalf("PassedGates[0].GateName = %q, want %q", loaded.PassedGates[0].GateName, "design-gate")
	}
	if !loaded.PassedGates[0].Passed {
		t.Fatal("PassedGates[0].Passed = false, want true")
	}
	if loaded.PassedGates[1].GateName != "code-gate" {
		t.Fatalf("PassedGates[1].GateName = %q, want %q", loaded.PassedGates[1].GateName, "code-gate")
	}
	if loaded.PassedGates[1].Passed {
		t.Fatal("PassedGates[1].Passed = true, want false")
	}
	if len(loaded.PassedGates[1].Violations) != 1 {
		t.Fatalf("PassedGates[1].Violations len = %d, want 1", len(loaded.PassedGates[1].Violations))
	}
	v := loaded.PassedGates[1].Violations[0]
	if v.Type != "completeness" || v.Severity != "high" {
		t.Fatalf("Violation = %+v, unexpected", v)
	}
	if !loaded.PassedGates[1].EliminationSet {
		t.Fatal("PassedGates[1].EliminationSet = false, want true")
	}

	// Verify StageOutput round-trip
	if string(loaded.StageOutput) != `{"stage":"build","files":["main.go"]}` {
		t.Fatalf("StageOutput = %s, unexpected", string(loaded.StageOutput))
	}
}

// TestCheckpoint_WorkspaceURIRoundTrip verifies that a checkpoint's
// WorkspaceURI is durably persisted and recovered via both LoadCheckpoint and
// ListCheckpoints. Without this the worker could never rehydrate a workspace
// after a restart (the in-memory URI would be lost on Save).
func TestCheckpoint_WorkspaceURIRoundTrip(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	cp := executor.GateCheckpoint{
		TaskID:        "task-uri-1",
		LeaseToken:    "lease-uri-1",
		WorkspacePath: "/tmp/workspace/task-uri-1",
		WorkspaceURI:  "gs://weft-workspaces/task-uri-1/workspace.tar.gz",
		PassedGates:   []gate.GateResult{{Passed: true, GateName: "verification"}},
		StageOutput:   json.RawMessage(`{}`),
		GateNames:     []string{"verification"},
		CreatedAt:     now,
		ExpiresAt:     now.Add(time.Hour),
	}

	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	loaded, err := store.LoadCheckpoint(ctx, "task-uri-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if loaded.WorkspaceURI != cp.WorkspaceURI {
		t.Errorf("LoadCheckpoint WorkspaceURI = %q, want %q", loaded.WorkspaceURI, cp.WorkspaceURI)
	}

	listed, err := store.ListCheckpoints(ctx)
	if err != nil {
		t.Fatalf("ListCheckpoints: %v", err)
	}
	var found bool
	for _, c := range listed {
		if c.TaskID == "task-uri-1" {
			found = true
			if c.WorkspaceURI != cp.WorkspaceURI {
				t.Errorf("ListCheckpoints WorkspaceURI = %q, want %q", c.WorkspaceURI, cp.WorkspaceURI)
			}
		}
	}
	if !found {
		t.Fatal("ListCheckpoints did not return the saved checkpoint")
	}
}

func TestCheckpoint_LoadNotFound(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	_, err := store.LoadCheckpoint(ctx, "nonexistent-task")
	if !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("LoadCheckpoint error = %v, want ErrNotFound", err)
	}
}

func TestCheckpoint_DeleteIdempotent(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	// Delete a checkpoint that was never saved -- should not error.
	if err := store.DeleteCheckpoint(ctx, "never-saved"); err != nil {
		t.Fatalf("DeleteCheckpoint on non-existent: %v", err)
	}
}

func TestCheckpoint_SaveOverwrite(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)

	// Save initial checkpoint
	cp1 := executor.GateCheckpoint{
		TaskID:        "task-overwrite",
		LeaseToken:    "lease-1",
		WorkspacePath: "/tmp/ws1",
		PassedGates: []gate.GateResult{
			{Passed: true, GateName: "gate-a"},
		},
		StageOutput: json.RawMessage(`{"v":1}`),
		RetryCount:  1,
		CreatedAt:   now,
		ExpiresAt:   now.Add(10 * time.Minute),
	}
	if err := store.SaveCheckpoint(ctx, cp1); err != nil {
		t.Fatalf("SaveCheckpoint (first): %v", err)
	}

	// Save again with different values
	cp2 := executor.GateCheckpoint{
		TaskID:        "task-overwrite",
		LeaseToken:    "lease-2",
		WorkspacePath: "/tmp/ws2",
		PassedGates: []gate.GateResult{
			{Passed: true, GateName: "gate-a"},
			{Passed: true, GateName: "gate-b"},
		},
		StageOutput: json.RawMessage(`{"v":2}`),
		RetryCount:  5,
		CreatedAt:   now,
		ExpiresAt:   now.Add(20 * time.Minute),
	}
	if err := store.SaveCheckpoint(ctx, cp2); err != nil {
		t.Fatalf("SaveCheckpoint (second): %v", err)
	}

	loaded, err := store.LoadCheckpoint(ctx, "task-overwrite")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}

	if loaded.LeaseToken != "lease-2" {
		t.Fatalf("LeaseToken = %q, want %q", loaded.LeaseToken, "lease-2")
	}
	if loaded.WorkspacePath != "/tmp/ws2" {
		t.Fatalf("WorkspacePath = %q, want %q", loaded.WorkspacePath, "/tmp/ws2")
	}
	if loaded.RetryCount != 5 {
		t.Fatalf("RetryCount = %d, want 5", loaded.RetryCount)
	}
	if len(loaded.PassedGates) != 2 {
		t.Fatalf("PassedGates len = %d, want 2", len(loaded.PassedGates))
	}
	if string(loaded.StageOutput) != `{"v":2}` {
		t.Fatalf("StageOutput = %s, want {\"v\":2}", string(loaded.StageOutput))
	}
}

func TestCheckpoint_ListCheckpoints(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)

	// Insert two checkpoints.
	cp1 := executor.GateCheckpoint{
		TaskID:        "task-list-1",
		LeaseToken:    "lease-1",
		WorkspacePath: "/tmp/ws1",
		PassedGates:   []gate.GateResult{{Passed: true, GateName: "gate-a"}},
		StageOutput:   json.RawMessage(`{}`),
		RetryCount:    0,
		GateNames:     []string{"gate-a", "gate-b"},
		CreatedAt:     now,
		ExpiresAt:     now.Add(1 * time.Hour),
	}
	cp2 := executor.GateCheckpoint{
		TaskID:        "task-list-2",
		LeaseToken:    "lease-2",
		WorkspacePath: "/tmp/ws2",
		PassedGates:   []gate.GateResult{},
		StageOutput:   json.RawMessage(`{"v":2}`),
		RetryCount:    1,
		GateNames:     []string{"gate-x"},
		CreatedAt:     now,
		ExpiresAt:     now.Add(2 * time.Hour),
	}

	if err := store.SaveCheckpoint(ctx, cp1); err != nil {
		t.Fatalf("SaveCheckpoint cp1: %v", err)
	}
	if err := store.SaveCheckpoint(ctx, cp2); err != nil {
		t.Fatalf("SaveCheckpoint cp2: %v", err)
	}

	results, err := store.ListCheckpoints(ctx)
	if err != nil {
		t.Fatalf("ListCheckpoints: %v", err)
	}

	if len(results) != 2 {
		t.Fatalf("ListCheckpoints returned %d results, want 2", len(results))
	}

	// Build a map for order-independent assertion.
	byID := make(map[string]executor.GateCheckpoint)
	for _, r := range results {
		byID[r.TaskID] = r
	}

	r1, ok := byID["task-list-1"]
	if !ok {
		t.Fatal("task-list-1 not found in results")
	}
	if r1.LeaseToken != "lease-1" {
		t.Errorf("task-list-1 LeaseToken = %q, want %q", r1.LeaseToken, "lease-1")
	}
	if len(r1.GateNames) != 2 || r1.GateNames[0] != "gate-a" || r1.GateNames[1] != "gate-b" {
		t.Errorf("task-list-1 GateNames = %v, want [gate-a gate-b]", r1.GateNames)
	}

	r2, ok := byID["task-list-2"]
	if !ok {
		t.Fatal("task-list-2 not found in results")
	}
	if r2.RetryCount != 1 {
		t.Errorf("task-list-2 RetryCount = %d, want 1", r2.RetryCount)
	}
	if len(r2.GateNames) != 1 || r2.GateNames[0] != "gate-x" {
		t.Errorf("task-list-2 GateNames = %v, want [gate-x]", r2.GateNames)
	}
}

func TestCheckpoint_ListCheckpointsEmpty(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	results, err := store.ListCheckpoints(ctx)
	if err != nil {
		t.Fatalf("ListCheckpoints: %v", err)
	}
	if len(results) != 0 {
		t.Errorf("ListCheckpoints returned %d results on empty table, want 0", len(results))
	}
}

func TestCheckpoint_GateNamesRoundTrip(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)

	cp := executor.GateCheckpoint{
		TaskID:        "task-gn",
		LeaseToken:    "lease-gn",
		WorkspacePath: "/tmp/ws-gn",
		PassedGates:   []gate.GateResult{},
		StageOutput:   json.RawMessage(`{}`),
		RetryCount:    0,
		GateNames:     []string{"verification", "code_review", "design_review"},
		CreatedAt:     now,
		ExpiresAt:     now.Add(1 * time.Hour),
	}

	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	loaded, err := store.LoadCheckpoint(ctx, "task-gn")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}

	if len(loaded.GateNames) != 3 {
		t.Fatalf("GateNames len = %d, want 3", len(loaded.GateNames))
	}
	expected := []string{"verification", "code_review", "design_review"}
	for i, name := range expected {
		if loaded.GateNames[i] != name {
			t.Errorf("GateNames[%d] = %q, want %q", i, loaded.GateNames[i], name)
		}
	}
}

func TestCheckpoint_DeleteThenLoadNotFound(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)

	cp := executor.GateCheckpoint{
		TaskID:        "task-delete-me",
		LeaseToken:    "lease-del",
		WorkspacePath: "/tmp/ws-del",
		PassedGates:   []gate.GateResult{},
		StageOutput:   json.RawMessage(`{}`),
		RetryCount:    0,
		CreatedAt:     now,
		ExpiresAt:     now.Add(10 * time.Minute),
	}
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	// Verify it exists
	if _, err := store.LoadCheckpoint(ctx, "task-delete-me"); err != nil {
		t.Fatalf("LoadCheckpoint before delete: %v", err)
	}

	// Delete
	if err := store.DeleteCheckpoint(ctx, "task-delete-me"); err != nil {
		t.Fatalf("DeleteCheckpoint: %v", err)
	}

	// Load should return ErrNotFound
	_, err := store.LoadCheckpoint(ctx, "task-delete-me")
	if !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("LoadCheckpoint after delete = %v, want ErrNotFound", err)
	}
}
