package poolbackend

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

const fixtureTTL = time.Minute

func workerFixture(t *testing.T) (*poolstore.Store, *Worker, *time.Time, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 1, 0, 0, 100, time.UTC)
	store, err := poolstore.Open(t.Context(), root, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	w, err := NewWorker(store, root, "local", fixtureTTL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.Register(t.Context(), worker.WorkerIdentity{WorkerID: "worker", Engines: []string{"engine"}})
	if err != nil || !r.Accepted {
		t.Fatalf("register backend = %+v, %v", r, err)
	}
	return store, w, &now, root
}

func dispatchFixture(t *testing.T, store *poolstore.Store, when time.Time, id, task string) poolstore.Run {
	t.Helper()
	raw, err := json.Marshal(LeaseRequest{
		TaskSpec: json.RawMessage(`{"prompt":"run the fixture"}`),
		Contract: executor.TaskContract{Model: "frozen-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.BeginAdmission(t.Context(), poolstore.EnqueueRequest{
		RunID: id, AdmissionKey: "occurrence/" + id, AdmissionDigest: "digest/" + id, TaskRef: task,
		DispatchedAt: when, Target: "local", RequiredEngine: "engine", Request: raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err = store.PublishAdmission(t.Context(), run.AdmissionRef())
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func leaseFixture(t *testing.T, w *Worker, run poolstore.Run) (*executor.TaskLease, context.Context) {
	t.Helper()
	lease, err := w.LeaseTask(t.Context())
	if err != nil {
		t.Fatalf("lease taskless run: %v", err)
	}
	if lease.TaskID != "" || lease.Run.RunID != run.RunID || lease.LeaseToken != run.RowKey ||
		lease.ExecutionID == "" || lease.Contract.Model != "frozen-model" || lease.RequiredEngine != "engine" ||
		lease.LeaseTimeout != fixtureTTL || string(lease.TaskSpec) != `{"prompt":"run the fixture"}` {
		t.Fatalf("incorrect frozen taskless lease: %+v", lease)
	}
	binding := executor.LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease}
	return lease, executor.WithLeaseBinding(t.Context(), binding)
}

func TestWorkerTasklessLeaseRenewProgressAndComplete(t *testing.T) {
	store, w, now, _ := workerFixture(t)
	run := dispatchFixture(t, store, *now, "complete", "")
	lease, ctx := leaseFixture(t, w, run)
	*now = now.Add(20 * time.Second)
	renew, err := w.RenewLease(ctx, lease.Run.Lease)
	if err != nil || renew.Lease != lease.Run.Lease || !renew.ServerTime.Equal(*now) || !renew.ExpiresAt.Equal(now.Add(fixtureTTL)) {
		t.Fatalf("renewal = %+v, %v", renew, err)
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	sink := executor.NewLegacyEventSink(binding, executor.LegacyEventPorts{Source: w})
	session, err := executor.NewRunEventSession(binding, sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	source := executor.NewSinkTaskSource(session, w)
	if err := source.AckTask(ctx, lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
	if err := source.Progress(ctx, lease.LeaseToken, 50, "working"); err != nil {
		t.Fatal(err)
	}
	ref := &executor.WorkspaceResultRef{Branch: "retained-work", HeadCommit: "head"}
	for range 2 {
		if err := w.Complete(ctx, lease.LeaseToken, executor.RunResult{Success: true, WorkspaceResultRef: ref}); err != nil {
			t.Fatalf("complete: %v", err)
		}
	}
	receipt, err := store.InspectTerminal(ctx, run.RowKey, 1)
	if err != nil || receipt.Kind != poolstore.TerminalComplete || !reflect.DeepEqual(receipt.ResultRef, ref) {
		t.Fatalf("completion receipt = %+v, %v", receipt, err)
	}
	if _, err := w.LeaseTask(t.Context()); !errors.Is(err, executor.ErrNoTasks) {
		t.Fatalf("terminal run remained eligible: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Heartbeat(t.Context()); err == nil {
		t.Fatal("closed session accepted a heartbeat")
	}
}

func TestWorkerTasklessDeclineAndStaleReports(t *testing.T) {
	store, w, now, _ := workerFixture(t)
	run := dispatchFixture(t, store, *now, "decline", "")
	lease, old := leaseFixture(t, w, run)
	if _, err := w.RenewLease(old, lease.Run.Lease); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Second)
	if err := w.DeclineLease(old, lease.Run.Lease); err != nil {
		t.Fatalf("decline taskless offer: %v", err)
	}
	if grant, err := store.GetGrant(t.Context(), run.RunID, 1); err != nil || grant.ExpiresAt != timefmt.Format(*now) {
		t.Fatalf("decline expiry = %q, %v", grant.ExpiresAt, err)
	}
	fresh, ctx := leaseFixture(t, w, run)
	if fresh.LeaseToken != lease.LeaseToken || fresh.LeaseGeneration == lease.LeaseGeneration ||
		fresh.Run.Attempt != lease.Run.Attempt+1 || fresh.ExecutionID == lease.ExecutionID {
		t.Fatal("regrant changed stable token or failed to fence stale execution")
	}
	if err := w.Complete(old, lease.LeaseToken, executor.RunResult{Success: true}); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("stale completion = %v", err)
	}
	if _, err := w.RenewLease(ctx, fresh.Run.Lease); err != nil {
		t.Fatalf("stale report affected successor: %v", err)
	}
}

func TestWorkerTasklessNonSuccessReportsAndTargetedLoss(t *testing.T) {
	for _, kind := range []poolstore.TerminalKind{poolstore.TerminalFail, poolstore.TerminalEscalate} {
		t.Run(string(kind), func(t *testing.T) {
			store, w, now, _ := workerFixture(t)
			run := dispatchFixture(t, store, *now, "non-success", "")
			lease, ctx := leaseFixture(t, w, run)
			if err := w.AckTask(ctx, lease.LeaseToken); err != nil {
				t.Fatal(err)
			}
			ctx = executor.WithProcessDrainEvidence(ctx, executor.DrainEvidence{
				State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch,
			})
			var err error
			if kind == poolstore.TerminalFail {
				err = w.Fail(ctx, lease.LeaseToken, "fixture failure")
			} else {
				err = w.Escalate(ctx, lease.LeaseToken, executor.EscalationEvent{Reason: "fixture review"})
			}
			if err != nil {
				t.Fatalf("terminal report: %v", err)
			}
			receipt, err := store.InspectTerminal(ctx, run.RowKey, 1)
			if err != nil || receipt.Kind != kind || (kind == poolstore.TerminalEscalate && receipt.EscalationID == "") || receipt.CapacityHeld {
				t.Fatalf("non-success receipt = %+v, %v", receipt, err)
			}
		})
	}
	store, w, now, _ := workerFixture(t)
	run := dispatchFixture(t, store, *now, "loss", "")
	lease, ctx := leaseFixture(t, w, run)
	if err := w.AckTask(ctx, lease.LeaseToken); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(fixtureTTL)
	hb, err := w.Heartbeat(t.Context())
	if err != nil || !hb.OK || len(hb.LostLeases) != 1 {
		t.Fatalf("expired heartbeat = %+v, %v", hb, err)
	}
	loss := hb.LostLeases[0]
	if loss.ExecutionID != lease.ExecutionID || loss.TaskID != "" || loss.Lease != lease.Run.Lease ||
		loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("heartbeat loss wrong execution: %+v", loss)
	}
	ctx = executor.WithProcessDrainEvidence(ctx, executor.DrainEvidence{
		State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch,
	})
	if err := w.ReportLeaseLoss(ctx, loss); err != nil {
		t.Fatalf("lease loss settlement: %v", err)
	}
	leaseFixture(t, w, run)
}

func TestWorkerRefusesTaskBackedEffects(t *testing.T) {
	store, w, now, _ := workerFixture(t)
	dispatchFixture(t, store, *now, "task-backed", "task")
	if _, err := w.LeaseTask(t.Context()); !errors.Is(err, executor.ErrNoTasks) {
		t.Fatalf("taskless backend offered task-backed work: %v", err)
	}
	offer, err := store.AcquireNext(t.Context(), poolstore.AcquireNextRequest{
		WorkerSession: w.session, OperationKey: "task-backed", TTL: fixtureTTL,
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := offer.ExecutionRef(w.session.ProjectRoot).Binding
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	for _, err := range []error{
		w.LockTask(ctx, binding.TaskID, "locker"), w.UnlockTask(ctx, binding.TaskID, "locker"),
		w.AckTask(ctx, binding.Lease.Token), w.Progress(ctx, binding.Lease.Token, 1, "progress"),
		w.Complete(ctx, binding.Lease.Token, executor.RunResult{Success: true}),
		w.Fail(ctx, binding.Lease.Token, "failed"),
		w.Escalate(ctx, binding.Lease.Token, executor.EscalationEvent{Reason: "review"}),
		w.DeclineLease(ctx, binding.Lease),
		w.ReportLeaseLoss(ctx, executor.LeaseLoss{TaskID: binding.TaskID, ExecutionID: binding.ExecutionID, Lease: binding.Lease}),
	} {
		var refused *TaskCoordinationRequiredError
		if !errors.As(err, &refused) {
			t.Fatalf("task-backed effect = %v, want typed refusal", err)
		}
	}
	if _, err := store.InspectTerminal(ctx, offer.Run.RowKey, offer.Grant.Generation); !errors.Is(err, poolstore.ErrNotFound) {
		t.Fatalf("refused task acquired terminal result: %v", err)
	}
}

func TestInvalidTasklessLeaseDoesNotBlockLaterWork(t *testing.T) {
	store, w, now, _ := workerFixture(t)
	bad, err := store.BeginAdmission(t.Context(), poolstore.EnqueueRequest{
		RunID: "invalid", AdmissionKey: "invalid", AdmissionDigest: "invalid", Priority: 10,
		DispatchedAt: *now, Target: "local", RequiredEngine: "engine", Request: []byte("{}"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PublishAdmission(t.Context(), bad.AdmissionRef()); err != nil {
		t.Fatal(err)
	}
	good := dispatchFixture(t, store, *now, "valid", "")
	if _, err := w.LeaseTask(t.Context()); !errors.Is(err, poolstore.ErrInvalid) {
		t.Fatalf("invalid frozen lease = %v", err)
	}
	leaseFixture(t, w, good)
	receipt, err := store.InspectTerminal(t.Context(), bad.RowKey, 1)
	if err != nil || receipt.Kind != poolstore.TerminalFail {
		t.Fatalf("invalid lease terminal receipt = %+v, %v", receipt, err)
	}
}
