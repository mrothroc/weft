package pluginserver

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestProcessRecoverySchedulerCancellationFencesInFlightCensus(t *testing.T) {
	f, registry, b, lease, selected := schedulerAcceptedWorker(t)
	binding := executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease, Run: lease.Run}
	record := daemonproto.WorkerProcessRecordParams{Version: 1, Host: processRecoveryFixtureHost(t), Binding: binding, Record: daemonproto.ProcessLaunchRecord{Nonce: "cancel-launch", Phase: "launch_pending"}}
	redispatchRaceMustCall(t, b.handleProcessRecord, record)
	count := uint64(0)
	record.Record = daemonproto.ProcessLaunchRecord{Nonce: "cancel-launch", Phase: "finished", Uncertainty: "none", OutageCount: &count, Evidence: &execproc.ProcessEvidence{Nonce: "cancel-launch", NotStarted: true, DrainKnown: true}}
	redispatchRaceMustCall(t, b.handleProcessRecord, record)
	reconcile := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
	raw, _ := json.Marshal(reconcile)
	raw, err := registry.HandleRequest(t.Context(), "before-recovery", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
	if err != nil || len(snapshot.Observations) != 1 {
		t.Fatal("missing original cancellation authority", err)
	}
	authority := snapshot.Observations[0]
	redispatchRaceMustCall(t, b.handleLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}, ProcessDrain: &daemonproto.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*record.Record.Evidence}}})
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 || holds[0].Recovery == nil {
		t.Fatal("loss did not freeze recovery custody", err)
	}
	h := holds[0]
	begin := daemonproto.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: h.Revision, OperationID: uuid.NewString(), RecoveryDigest: h.Recovery.Digest, Host: h.Recovery.Host}
	redispatchRaceMustCall(t, b.handleProcessRecoveryApply, begin)
	finish := begin
	finish.Action, finish.OperationID, finish.CensusID, finish.ExpectedHoldRevision = "finish_census", uuid.NewString(), begin.OperationID, begin.ExpectedHoldRevision+1
	finish.Observation = h.Recovery
	finish.Drain = &daemonproto.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*record.Record.Evidence}}
	ready, proceed := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(ready)
		<-proceed
		_, err := schedulerWorkerCall(t, b.handleProcessRecoveryApply, finish)
		done <- err
	}()
	<-ready
	finishPending := true
	defer func() {
		if finishPending {
			close(proceed)
			<-done
		}
	}()
	successor := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "successor", h.Root, []string{"engine"})
	clock := time.Now().UTC().Add(24 * time.Hour)
	if err = successor.ConfigureLeaseClock(time.Minute, func() time.Time { return clock }); err != nil {
		t.Fatal(err)
	}
	if granted, e := successor.LeaseTask(t.Context()); !errors.Is(e, sqlite.ErrQueueEmpty) || granted != nil {
		t.Fatal("held task redelivered before cancellation", e)
	}
	cancel := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: authority.Transfer.Origin, Target: &daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: authority.Lifecycle.Binding, Handle: authority.Lifecycle.Handle, ExpectedProviderNamespace: selected.ProviderNamespace}, EffectID: "cancel-during-census"}
	cancel.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(cancel)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(cancel)
	if _, err = registry.HandleRequest(t.Context(), "cancel-during-census", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw); err != nil {
		t.Fatal(err)
	}
	before, err := f.store.GetProcessHold(t.Context(), h.ID)
	if err != nil {
		t.Fatal(err)
	}
	var generation string
	if err = f.store.DB().QueryRow("SELECT CAST(lease_generation AS TEXT) FROM task_queue WHERE id=?", h.QueueID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation == h.Lease.Generation || generation != before.RetirementGeneration || before.Lease.Generation != h.Lease.Generation {
		t.Fatal("production cancellation did not advance only current fences")
	}
	close(proceed)
	finishPending = false
	err = <-done
	var protocol interface{ ErrorKind() string }
	if !errors.As(err, &protocol) || protocol.ErrorKind() != daemonproto.ErrorKindProcessHoldConflict {
		t.Fatal("cancelled generation accepted stale recovery census", err)
	}
	after, err := f.store.GetProcessHold(t.Context(), h.ID)
	if err != nil || after.Revision != before.Revision || after.CapacityState != "held" || after.PendingCensusID != before.PendingCensusID {
		t.Fatal("stale finish changed cancelled hold", err)
	}
	var receipts int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM worker_process_recovery_operations WHERE operation_id=?", finish.OperationID).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatal("stale finish recorded a receipt", err)
	}
}
