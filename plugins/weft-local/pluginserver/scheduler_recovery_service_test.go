package pluginserver

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestSchedulerProducer_ReconcileExpiredFirstPass(t *testing.T) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	f, _, _, lease, selected := schedulerAcceptedWorker(t, false)
	deadline := time.Now().UTC().Add(-time.Minute)
	if _, err := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE id=?", timefmt.Format(deadline), lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
	// A cold real backend, no timer, no reaper, exactly one call.
	r := schedulerProjectionRegistry(t, f)
	p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
	raw, _ := json.Marshal(p)
	raw, err := r.HandleRequest(t.Context(), "first-pass", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Observations) != 1 || got.Observations[0].Identity.State != "pending" || got.Observations[0].Identity.Run.RunID != lease.Run.RunID {
		t.Fatalf("FIRST pass did not recover same accepted run: %+v", got)
	}
	f.assertLifecycle(t, lease.TaskID, "todo", "")
	var generation int64
	var status string
	if err = f.store.DB().QueryRow("SELECT lease_generation,status FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&generation, &status); err != nil {
		t.Fatal(err)
	}
	old, err := strconv.ParseInt(lease.LeaseGeneration, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if generation <= old || status != "pending" {
		t.Fatalf("old grant not fenced: generation=%d status=%s", generation, status)
	}
}

func TestSchedulerProducer_RegrantUsesRecoveryFence(t *testing.T) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	f, _, oldWorker, lease, _ := schedulerAcceptedWorker(t, false)
	if _, err := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.store.WorkflowProjectRoot()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	successor, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = schedulerWorkerCall(t, successor.handleRegister, bindingRegisterParams("successor-worker", f.store.WorkflowProjectRoot())); err != nil {
		t.Fatal(err)
	}
	raw, err := schedulerWorkerCall(t, successor.handleLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.WorkerRunContractVersion})
	if err != nil {
		t.Fatal(err)
	}
	next, err := daemonproto.DecodeWorkerLease(raw)
	if err != nil {
		t.Fatal(err)
	}
	if next.Run.RunID != lease.Run.RunID || next.Run.Attempt != lease.Run.Attempt+1 || next.LeaseGeneration == lease.LeaseGeneration {
		t.Fatalf("regrant changed admission or reused grant: %+v", next.Run)
	}
	var acceptedKey string
	var grantVersion int
	if err = f.store.DB().QueryRow("SELECT admission_key,grant_run_contract_version FROM task_queue WHERE id=?", next.LeaseToken).Scan(&acceptedKey, &grantVersion); err != nil {
		t.Fatal(err)
	}
	if acceptedKey == "" || lease.Run.ProviderAdmissionKey != acceptedKey || next.Run.ProviderAdmissionKey != acceptedKey || grantVersion != hostproto.WorkerRunContractVersion {
		t.Fatalf("recovery changed accepted key or negotiated grant: predecessor=%q successor=%q accepted=%q version=%d", lease.Run.ProviderAdmissionKey, next.Run.ProviderAdmissionKey, acceptedKey, grantVersion)
	}
	f.assertLifecycle(t, lease.TaskID, "todo", "")
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	_, err = schedulerWorkerCall(t, oldWorker.handleFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref}, LeaseToken: lease.LeaseToken, Reason: "late predecessor"})
	if err == nil {
		t.Fatal("old grant settled successor")
	}
	var status string
	if err = f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&status); err != nil || status != "leased" {
		t.Fatalf("late report damaged successor: %s %v", status, err)
	}
}

func TestSchedulerProducer_ReconcileExpiredSelection(t *testing.T) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "expired unsubmitted selection")
	selected := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "expired-selection", "acquire"))
	if _, err := f.store.DB().Exec("UPDATE dispatch_lifecycle_handles SET expires_at=? WHERE authority_kind='task_execution' AND task_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), task); err != nil {
		t.Fatal(err)
	}
	p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, Limit: 1}
	raw, _ := json.Marshal(p)
	if _, err := schedulerProjectionRegistry(t, f).HandleRequest(t.Context(), "first", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw); err != nil {
		t.Fatal(err)
	}
	f.assertLifecycle(t, task, "todo", "")
	resolved := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "expired-selection", "resolve"))
	if resolved.GrantState != "released" {
		t.Fatalf("selection expiry was not durably recovered: %+v", resolved)
	}
}
