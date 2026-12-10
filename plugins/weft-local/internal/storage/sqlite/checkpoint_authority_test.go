package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestManagedScopedCheckpointRefusesExpiredGrant(t *testing.T) {
	store := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(store.DB(), "holder", []string{"engine"})
	leaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
	now := time.Now().UTC()
	if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if err := leaser.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "managed-task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{TaskID: grant.TaskID, ExecutionID: grant.RowID, Lease: executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	checkpoints := NewLeaseCheckpointStore(leaser)
	cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: grant.TaskID, LeaseToken: grant.RowID, LeaseGeneration: grant.LeaseGeneration, ExecutionID: binding.ExecutionID, WorkspacePath: "retained-workspace", GateNames: []string{"inspect"}})
	if err := checkpoints.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("live managed grant refused: %v", err)
	}
	now = now.Add(time.Minute)
	cp.WorkspacePath = "stale-writer"
	var loss *executor.LeaseLostError
	if err := checkpoints.SaveCheckpoint(ctx, cp); !errors.As(err, &loss) {
		t.Fatalf("expired managed grant checkpoint write must report lease loss, got %v", err)
	}
	got, err := checkpoints.LoadCheckpoint(t.Context(), cp.TaskID)
	if err != nil || got == nil || got.WorkspacePath != "retained-workspace" {
		t.Fatalf("refused checkpoint changed retained evidence: %+v, %v", got, err)
	}
}

func TestBoundCheckpointWithoutScopeRefuses(t *testing.T) {
	s := newTestStore(t)
	cp := NewSQLiteCheckpointStore(s.DB())
	binding := executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	if err := cp.SaveCheckpoint(ctx, executor.GateCheckpoint{TaskID: "task", LeaseToken: "row", LeaseGeneration: "1", ExecutionID: "execution"}); err == nil {
		t.Fatal("unscoped bound checkpoint write admitted")
	}
	if err := cp.DeleteCheckpoint(ctx, "task"); err == nil {
		t.Fatal("unscoped bound checkpoint deletion admitted")
	}
}

func TestSaveCheckpointRejectsTaskBindingMismatch(t *testing.T) {
	for _, transaction := range []bool{false, true} {
		name := "direct"
		if transaction {
			name = "existing-transaction"
		}
		t.Run(name, func(t *testing.T) {
			store := newTestStore(t)
			leaser := NewSQLiteTaskLeaser(store.DB(), "holder", []string{"codex", "engine"})
			if err := leaser.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "owned-task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := leaser.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			binding := executor.LeaseBinding{TaskID: grant.TaskID, ExecutionID: "execution", Lease: executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}}
			ctx := executor.WithLeaseBinding(t.Context(), binding)
			checkpoints := NewLeaseCheckpointStore(leaser)
			original := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: grant.TaskID, LeaseToken: grant.RowID, LeaseGeneration: grant.LeaseGeneration, ExecutionID: binding.ExecutionID, WorkspacePath: "original-workspace", GateNames: []string{"inspect"}})
			if err := checkpoints.SaveCheckpoint(ctx, original); err != nil {
				t.Fatalf("matching checkpoint positive control: %v", err)
			}
			mismatch := original
			mismatch.TaskID = "other-task"
			save := func(scoped context.Context) error { return checkpoints.SaveCheckpoint(scoped, mismatch) }
			if transaction {
				err = leaser.WithLeaseMutation(ctx, store, false, func(scoped context.Context, _ storage.Store) error { return save(scoped) })
			} else {
				err = save(ctx)
			}
			if err == nil || !strings.Contains(err.Error(), "checkpoint capture mismatch") {
				t.Fatalf("task-binding mismatch not rejected at capture check: %v", err)
			}
			var foreign int
			if err := store.DB().QueryRow(`SELECT COUNT(*) FROM gate_checkpoints WHERE task_id=?`, mismatch.TaskID).Scan(&foreign); err != nil {
				t.Fatal(err)
			}
			if foreign != 0 {
				t.Fatal("task-binding mismatch wrote foreign checkpoint")
			}
			retained, err := checkpoints.LoadCheckpoint(t.Context(), original.TaskID)
			if err != nil || retained.ExecutionID != original.ExecutionID || retained.WorkspacePath != original.WorkspacePath {
				t.Fatalf("mismatch changed original checkpoint: %+v %v", retained, err)
			}
		})
	}
}
