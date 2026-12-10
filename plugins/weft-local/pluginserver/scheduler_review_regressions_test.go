package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func enterSchedulerWorkerCheckedWork(t *testing.T, b *daemonWorkerBackend, lease daemonproto.WorkerLeaseResult) {
	t.Helper()
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	p := hostproto.BoundWorkerWorkflowStateParams{
		WorkerExecutionBinding:    daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref},
		WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: lease.LeaseToken, From: "claimed", State: "in_progress"},
	}
	if _, err := schedulerWorkerCall(t, b.handleWorkflowState, p); err != nil {
		t.Fatal(err)
	}
}

func schedulerReviewComplete(t *testing.T, f *redispatchFixture) daemonproto.WorkerLeaseResult {
	t.Helper()
	b, lease := schedulerHostWorker(t, f)
	enterSchedulerWorkerCheckedWork(t, b, lease)
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	if _, err := schedulerWorkerCall(t, b.handleComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref}, LeaseToken: lease.LeaseToken}); err != nil {
		t.Fatal(err)
	}
	return lease
}

func TestSchedulerProducer_CompletedHistoryDoesNotBlockAdmission(t *testing.T) {
	f := newRedispatchFixture(t)
	h := newSchedulerHostFixture(t, f)
	retired := map[string]bool{}
	for i := 0; i < 3; i++ {
		f.createTask(t, "retained completed history")
		if err := h.producer(t).Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		lease := schedulerReviewComplete(t, f)
		if err := h.producer(t).Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		retired[lease.Run.RunID] = true
	}
	f.createTask(t, "terminal slot awaiting retirement")
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	terminal := schedulerReviewComplete(t, f)
	next := f.createTask(t, "new work after retained history")
	// Deterministic budget exhaustion: visiting retained history costs more than
	// this pass's total budget. No wall-clock race or artificial timeout increase.
	historicalVisits := 0
	h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		raw, err := h.registry.HandleRequest(ctx, "history-budget", "daemon", method, p)
		if err == nil && method == daemonproto.MethodSchedulerDispatchReconcile {
			var result daemonproto.SchedulerDispatchReconcileResult
			if e := json.Unmarshal(raw, &result); e != nil {
				return nil, e
			}
			for _, o := range result.Observations {
				if retired[o.Identity.Run.RunID] {
					historicalVisits++
					return nil, context.DeadlineExceeded
				}
			}
		}
		return raw, schedulerResponseEvidence(err)
	}, func() []string { return []string{"engine"} })
	h.deps.Enqueuer = h.queue
	for i := 0; i < 2; i++ {
		if err := h.producer(t).Pass(t.Context()); err != nil {
			t.Fatalf("later pass stalled behind completed history: %v", err)
		}
	}
	if historicalVisits != 0 {
		t.Fatalf("rescanned %d retired runs", historicalVisits)
	}
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending' AND run_id<>?", next, terminal.Run.RunID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("terminal slot never reused: %d %v", n, err)
	}
}

func TestSchedulerProducer_ReopenedTerminalGetsNewOccurrence(t *testing.T) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "intentional later occurrence")
	h := newSchedulerHostFixture(t, f)
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
	if err != nil || len(before) != 1 {
		t.Fatalf("initial slot: %v %v", before, err)
	}
	first := schedulerReviewComplete(t, f)
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.taskSvc.TransitionTask(t.Context(), task, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "intentional new work", Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
	if err != nil || len(after) != 1 {
		t.Fatalf("reopened slot: %v %v", after, err)
	}
	a, b := before[0], after[0]
	if a.LeaseReceipt.OccurrenceID == b.LeaseReceipt.OccurrenceID || a.Key == b.Key || a.RunID == b.RunID || a.ProviderAdmissionKey == b.ProviderAdmissionKey {
		t.Fatalf("reopened terminal replayed old identity: before=%+v after=%+v", a, b)
	}
	second := schedulerReviewComplete(t, f)
	if second.Run.RunID == first.Run.RunID || second.TaskID != task {
		t.Fatalf("not a new worker execution: %+v %+v", first, second)
	}
}

func TestSchedulerProducer_ReopenedSourceCancellationGetsNewOccurrence(t *testing.T) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "intentional occurrence after source cancellation")
	before := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "before-source-cancel", "acquire"))
	command := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: daemonproto.SchedulerDispatchOrigin{ProviderNamespace: before.ProviderNamespace, RepoRoot: before.RepoRoot, WorkKey: task, OccurrenceID: before.OccurrenceID, AdmissionKey: before.AdmissionKey}, Source: &before.Grant.Acquisition, EffectID: "cancel-before-publication"}
	var err error
	command.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(command)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	registry := schedulerProjectionRegistry(t, f)
	response, err := registry.HandleRequest(t.Context(), "source-cancel", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := daemonproto.DecodeSchedulerDispatchCancelResult(response)
	if err != nil || receipt.Result != "applied" {
		t.Fatalf("source cancellation: %+v %v", receipt, err)
	}
	f.assertLifecycle(t, task, "cancelled", "")
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND task_id=?", task).Scan(&count); err != nil || count != 0 {
		t.Fatalf("source-only cancellation published a candidate: %d %v", count, err)
	}
	response, err = registry.HandleRequest(t.Context(), "source-cancel-replay", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := daemonproto.DecodeSchedulerDispatchCancelResult(response)
	if err != nil || replay != receipt {
		t.Fatalf("source cancellation receipt changed: %+v %v", replay, err)
	}
	if _, err := f.taskSvc.TransitionTask(t.Context(), task, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "intentional new work after cancellation", Force: true}); err != nil {
		t.Fatal(err)
	}
	after := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "after-source-cancel", "acquire"))
	if after.State != "granted" || before.OccurrenceID == after.OccurrenceID || before.AdmissionKey == after.AdmissionKey || before.Grant.Acquisition.AcquisitionID == after.Grant.Acquisition.AcquisitionID {
		t.Fatalf("reopened source cancellation reused identity: before=%+v after=%+v", before, after)
	}
	_, err = registry.HandleRequest(t.Context(), "old-source-cancel", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	var refusal interface{ ErrorKind() string }
	if !errors.As(err, &refusal) || refusal.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("old cancellation authorized new occurrence: %v", err)
	}
	f.assertLifecycle(t, task, "claimed", "daemon")
}

func TestSchedulerProducer_UnfinishedRetryKeepsOccurrence(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, nil)
	backend := deps.Enqueuer.(dispatch.SchedulerBackend)
	if _, err := backend.NackSchedulerAcquisition(t.Context(), daemonproto.SchedulerNackParams{Version: 1, Acquisition: selected.Grant.Acquisition, Reason: "known unsent retry"}); err != nil {
		t.Fatal(err)
	}
	next := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "fresh-retry-reservation", "acquire"))
	if next.OccurrenceID != selected.OccurrenceID || next.AdmissionKey != selected.AdmissionKey || next.Grant.Acquisition.AcquisitionID == selected.Grant.Acquisition.AcquisitionID {
		t.Fatalf("unfinished retry identity changed: %+v %+v", selected, next)
	}
}

func TestSchedulerProducer_PublishedCandidateExactCancel(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	var transfer daemonproto.SchedulerDispatchTransferParams
	f, deps, selected := schedulerServiceFixture(t, func(ctx context.Context, method string, p json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if schedulerOwnershipTransfer(t, method, p) {
			if err := json.Unmarshal(p, &transfer); err != nil {
				return nil, err
			}
			close(entered)
			<-resume
		}
		return next(ctx, method, p)
	})
	s := dispatch.NewService(deps)
	prepared, err := s.PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	done := make(chan error, 1)
	go func() { _, err := prepared.Submit(t.Context()); done <- err }()
	<-entered
	released := false
	defer func() {
		if !released {
			close(resume)
			<-done
		}
	}()
	handled, err := s.CancelSchedulerTask(t.Context(), selected.Grant.Item.Key)
	if err != nil || !handled {
		t.Fatalf("published candidate cannot be cancelled: handled=%v err=%v", handled, err)
	}
	var phase string
	if err := f.store.DB().QueryRow("SELECT phase FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND run_id=?", transfer.Target.Binding.RunID).Scan(&phase); err != nil || phase != "rejected" {
		t.Fatalf("candidate not sealed: %q %v", phase, err)
	}
	close(resume)
	released = true
	if err := <-done; err == nil {
		t.Fatal("delayed transfer executed cancelled candidate")
	}
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE run_id=?", transfer.Target.Binding.RunID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cancelled candidate executed: %d %v", n, err)
	}
	// Replacing the source must fence the captured candidate, even on replay.
	if _, err := f.store.DB().Exec("UPDATE dispatch_lifecycle_handles SET generation=generation+1 WHERE authority_kind='task_execution' AND task_id=?", selected.Grant.Item.Key); err != nil {
		t.Fatal(err)
	}
	_, err = s.CancelSchedulerTask(t.Context(), selected.Grant.Item.Key)
	var refusal interface{ ErrorKind() string }
	if !errors.As(err, &refusal) || refusal.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("stale candidate cancellation was not refused: %v", err)
	}
}

func TestSchedulerProducer_PublishedBeforeOpenExactCancel(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, nil)
	s := dispatch.NewService(deps)
	prepared, err := s.PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	handled, err := s.CancelSchedulerTask(t.Context(), selected.Grant.Item.Key)
	if err != nil || !handled {
		t.Fatalf("published candidate before open cannot be cancelled: handled=%v err=%v", handled, err)
	}
	if _, err := prepared.Submit(t.Context()); err == nil {
		t.Fatal("cancelled publication opened/transferred later")
	}
	f.assertLifecycle(t, selected.Grant.Item.Key, "cancelled", "")
	backend := deps.Enqueuer.(dispatch.SchedulerBackend)
	contract, err := s.SchedulerContract(t.Context(), backend)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileScheduler(t.Context(), backend, contract); err != nil {
		t.Fatalf("cancelled publication did not recover: %v", err)
	}
	if count, err := deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), deps.ProjectRoot); err != nil || count != 0 {
		t.Fatalf("cancelled publication retained quota: %d %v", count, err)
	}
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", selected.Grant.Item.Key).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cancelled unpublished provider handle executed: %d %v", n, err)
	}
}

func TestSchedulerProducer_CancelDoesNotStealOpeningOwner(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	var opens atomic.Int32
	f, deps, selected := schedulerServiceFixture(t, func(ctx context.Context, method string, p json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if method == daemonproto.MethodDispatchLifecycleOpen && opens.Add(1) == 1 {
			close(entered)
			<-resume
		}
		return next(ctx, method, p)
	})
	s := dispatch.NewService(deps)
	prepared, err := s.PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	done := make(chan error, 1)
	go func() { _, err := prepared.Submit(t.Context()); done <- err }()
	<-entered
	released := false
	defer func() {
		if !released {
			close(resume)
			<-done
		}
	}()
	handled, err := s.CancelSchedulerTask(t.Context(), selected.Grant.Item.Key)
	if !handled || !errors.Is(err, admissionstore.ErrEffectBusy) || opens.Load() != 1 {
		t.Fatalf("cancel stole opening owner: handled=%v opens=%d err=%v", handled, opens.Load(), err)
	}
	if count, err := deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), deps.ProjectRoot); err != nil || count != 1 {
		t.Fatalf("busy cancel retired owner capacity: %d %v", count, err)
	}
	close(resume)
	released = true
	if err := <-done; err != nil {
		t.Fatalf("busy cancellation fenced live preparation: %v", err)
	}
	f.assertLifecycle(t, selected.Grant.Item.Key, "todo", "")
}
