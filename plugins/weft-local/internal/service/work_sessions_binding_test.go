package service

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSuccessorSessionDropsTerminalMetadata(t *testing.T) {
	for _, status := range []model.WorkSessionStatus{model.WorkSessionStatusRevoked, model.WorkSessionStatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			_, store := newPluginTestTaskService(t)
			ctx := context.Background()
			ws, err := store.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "agent", TaskID: "task", RepoRoot: "/root", BaselineGitSHA: "baseline", Metadata: map[string]string{"lineage": "preserved"}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.EndWorkSession(ctx, ws.ID, model.EndWorkSession{Status: status, Metadata: map[string]string{"lease_loss_reason": "expired", "terminal_reason": "cancelled", "lease_loss_observed_at": "old-time"}})
			if err != nil {
				t.Fatal(err)
			}
			id, err := BindWorkSessionExecution(ctx, store, ws.ID, "task", "/root", map[string]string{"lease_execution_id": "new-run"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.GetWorkSession(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"lease_loss_reason", "terminal_reason", "lease_loss_observed_at"} {
				if _, ok := got.Metadata[key]; ok {
					t.Errorf("active successor retained terminal key %s", key)
				}
			}
			if got.Status != model.WorkSessionStatusActive || got.BaselineGitSHA != "baseline" || got.Metadata["lineage"] != "preserved" || got.Metadata["previous_work_session_id"] != ws.ID || got.Metadata["lease_execution_id"] != "new-run" {
				t.Fatalf("successor lost lineage or binding: %+v", got)
			}
			old, err := store.GetWorkSession(ctx, ws.ID)
			if err != nil || old.Metadata["lease_loss_reason"] != "expired" {
				t.Fatal("predecessor evidence changed")
			}
		})
	}
}

type storeWithoutSessionMetadata struct{ storage.Store }

func TestSessionBindingMissingCapabilityTypedAndClosed(t *testing.T) {
	_, store := newPluginTestTaskService(t)
	ctx := context.Background()
	ws, err := store.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "agent", TaskID: "task", RepoRoot: "/root"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = BindWorkSessionExecution(ctx, storeWithoutSessionMetadata{store}, ws.ID, "task", "/root", map[string]string{"lease_execution_id": "run"})
	var unsupported interface{ UnsupportedCapability() string }
	if !errors.As(err, &unsupported) || unsupported.UnsupportedCapability() != "work_session_metadata" {
		t.Fatalf("missing binding capability returned untyped error: %v", err)
	}
	got, getErr := store.GetWorkSession(ctx, ws.ID)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if got.Metadata["lease_execution_id"] != "" {
		t.Fatal("unsupported binding silently succeeded")
	}
}

func TestEmptyAcquisitionRootSessionClosureRequiresExactMetadata(t *testing.T) {
	for _, variant := range []string{"bound-empty", "missing-root", "conflicting-root"} {
		t.Run(variant, func(t *testing.T) {
			_, store := newPluginTestTaskService(t)
			metadata := map[string]string{"lease_execution_id": "execution", "lease_worker_id": "holder", "lease_id": "lease", "lease_queue_row_id": "row", "lease_generation": "1", "lease_root": ""}
			if variant == "missing-root" {
				delete(metadata, "lease_root")
			}
			if variant == "conflicting-root" {
				metadata["lease_root"] = "/boot"
			}
			ws, err := store.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: "task", AgentID: "dispatcher", RepoRoot: "", Metadata: metadata})
			if err != nil {
				t.Fatal(err)
			}
			binding := WorkSessionExecutionBinding{TaskID: "task", Root: "", WorkerID: "holder", ExecutionID: "execution", QueueRowID: "row", LeaseID: "lease", LeaseGeneration: "1"}
			err = CloseWorkSessionExecution(t.Context(), store, ws.ID, binding, model.WorkSessionStatusCancelled, map[string]string{"terminal_reason": "cancelled"})
			got, getErr := store.GetWorkSession(t.Context(), ws.ID)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if variant == "bound-empty" {
				if err != nil || got.Status != model.WorkSessionStatusCancelled {
					t.Fatal("explicit empty acquisition root refused closure:", err)
				}
			} else if !errors.Is(err, model.ErrForbidden) || got.Status != model.WorkSessionStatusActive {
				t.Fatal("missing/conflicting acquisition root accepted closure:", err)
			}
		})
	}
}

func TestTaskCancellationExecutionAcknowledgement(t *testing.T) {
	for _, variant := range []string{"same_execution", "successor", "different_outcome"} {
		t.Run(variant, func(t *testing.T) {
			_, store := newPluginTestTaskService(t)
			metadata := map[string]string{"lease_execution_id": "execution", "lease_worker_id": "holder", "lease_id": "lease", "lease_queue_row_id": "row", "lease_generation": "1", "lease_root": "/root"}
			ws, err := store.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: "task", AgentID: "holder", RepoRoot: "/root", Metadata: metadata})
			if err != nil {
				t.Fatal(err)
			}
			before, err := store.EndWorkSession(t.Context(), ws.ID, model.EndWorkSession{Status: model.WorkSessionStatusCancelled, Metadata: map[string]string{"terminal_reason": "task_cancelled"}})
			if err != nil {
				t.Fatal(err)
			}
			binding := WorkSessionExecutionBinding{TaskID: "task", Root: "/root", WorkerID: "holder", ExecutionID: "execution", QueueRowID: "row", LeaseID: "lease", LeaseGeneration: "1"}
			status := model.WorkSessionStatusCancelled
			if variant == "successor" {
				binding.LeaseGeneration = "2"
			}
			if variant == "different_outcome" {
				status = model.WorkSessionStatusRevoked
			}
			err = CloseWorkSessionExecution(t.Context(), store, ws.ID, binding, status, map[string]string{"terminal_reason": "cancelled", "lease_loss_reason": "cancelled"})
			if variant == "same_execution" && err != nil {
				t.Fatal(err)
			}
			if variant == "successor" && !errors.Is(err, model.ErrForbidden) {
				t.Fatalf("successor acknowledgement accepted: %v", err)
			}
			if variant == "different_outcome" && !errors.Is(err, model.ErrConflict) {
				t.Fatalf("different disposition accepted: %v", err)
			}
			after, getErr := store.GetWorkSession(t.Context(), ws.ID)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("acknowledgement rewrote durable cancellation: before=%+v after=%+v", before, after)
			}
		})
	}
}
