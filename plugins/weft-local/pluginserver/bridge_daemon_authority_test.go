package pluginserver

import (
	"context"
	"encoding/json"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestBridgePreflightsFenceCapturedGeneration(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	if err := b.bindOwner(b.ownerID(), root, []string{"codex", "engine"}); err != nil {
		t.Fatal(err)
	}
	if err := b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var lease coreproto.WorkerLeaseResult
	if err := json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
	if _, err := b.executionContext(t.Context(), coreproto.BindingFromContext(executor.WithLeaseBinding(t.Context(), binding)), "task"); err != nil {
		t.Fatal("matching captured grant refused: ", err)
	}
	if _, err := store.DB().Exec(`UPDATE task_queue SET lease_generation=lease_generation+1 WHERE task_id='task'`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.executionContext(t.Context(), coreproto.BindingFromContext(executor.WithLeaseBinding(t.Context(), binding)), "task"); err == nil {
		t.Fatal("bridge admitted superseded captured generation")
	}
	losses, err := b.heartbeatLosses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(losses) != 1 || losses[0].Reason != executor.LeaseLossRenewalRefused {
		t.Fatalf("heartbeat ignored superseded generation: %+v", losses)
	}
}

// A valid earlier SELECT cannot authorize a transaction begun after replacement.
func TestBridgeMutationRechecksAuthorityAfterPreflight(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "transaction fence"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := b.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "fenced audit", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	if err = b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var lease coreproto.WorkerLeaseResult
	if err = json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	binding := executor.LeaseBinding{TaskID: task.ID, ExecutionID: lease.ExecutionID, Lease: ref}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	if _, err = b.snapshotBinding().taskSvc.Claim(t.Context(), task.ID, b.ownerID()); err != nil {
		t.Fatal(err)
	}
	if _, err = b.executionContext(ctx, coreproto.BindingFromContext(ctx), task.ID); err != nil {
		t.Fatal("positive preflight refused:", err)
	}
	b.store = authorityInterleavingStore{Store: store, before: func() {
		if _, err := store.DB().Exec(`UPDATE task_queue SET lease_generation=2 WHERE id=?`, ref.Token); err != nil {
			t.Fatal(err)
		}
	}}
	raw, _ = json.Marshal(daemonproto.WorkerGateEvaluationParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), Record: executor.GateEvaluationRecord{TaskID: task.ID, GateName: "fenced"}})
	if _, err = b.handleGateEvaluation(ctx, raw); err == nil {
		t.Fatal("preflight authorized stale audit transaction")
	}
	var count int
	if err = store.DB().QueryRow(`SELECT COUNT(*) FROM task_progress WHERE task_id=?`, task.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal("stale transaction wrote gate audit")
	}
}

type authorityInterleavingStore struct {
	storage.Store
	before func()
}

func (s authorityInterleavingStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	s.before()
	return s.Store.WithTx(ctx, fn)
}
