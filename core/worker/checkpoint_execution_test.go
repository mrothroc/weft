package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkflowCheckpointCarriesExecutionIdentity(t *testing.T) {
	var lease executor.TaskLease
	if err := json.Unmarshal([]byte(`{"task_id":"task","lease_token":"token","execution_id":"execution-original","required_engine":"engine","contract":{"model":"model"}}`), &lease); err != nil {
		t.Fatal(err)
	}
	store := newCPMockCheckpointStore()
	w := NewWorkflowRunner(nil, nil, nil, nil)
	w.SetCheckpointStore(store)
	w.saveWorkflowCheckpoint(t.Context(), &lease, nil, nil, gate.StageOutput{}, 0, nil)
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
		t.Fatalf("workflow checkpoint lost execution identity: %s", wire)
	}
	if cp.RequiredEngine != "engine" || cp.Model != "model" {
		t.Fatal("checkpoint lost predecessor engine/model")
	}
}

func TestWorkflowCheckpointLossSkipsDehydration(t *testing.T) {
	lease := executor.TaskLease{Run: fixtureRun("token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", LeaseToken: "token"}
	store := &cpCaptureStore{inner: newCPMockCheckpointStore()}
	dehydrator := &stubWorkspaceDehydrator{uri: "uploaded"}
	w := NewWorkflowRunner(nil, nil, nil, nil)
	w.SetCheckpointStore(store)
	w.SetWorkspaceDehydrator(dehydrator)
	handle := newLeaseHandle(context.Background(), executor.LeaseBinding{}, nil, nil)
	handle.Lose(executor.LeaseLossExpired, nil)
	ctx := executor.WithLeaseLossGuard(context.Background(), handle)
	w.saveWorkflowCheckpoint(ctx, &lease, &executor.Workspace{RootDir: t.TempDir()}, nil, gate.StageOutput{}, 0, nil)
	if dehydrator.calls != 0 || store.lastSaved != nil {
		t.Fatalf("lost checkpoint uploaded workspace: uploads=%d saved=%v", dehydrator.calls, store.lastSaved != nil)
	}
}
