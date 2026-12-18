package pluginserver

import (
	"context"
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func schedulerWorkerCall(t *testing.T, fn func(context.Context, json.RawMessage) (json.RawMessage, error), p any) (json.RawMessage, error) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return fn(t.Context(), raw)
}

// schedulerAcceptedWorker registers a project-root worker: its expired
// scheduler run is re-dispatched. An expired tmpdir run is held instead
// (TestSchedulerRecoveryHoldsExpiredTmpdirRun).
func schedulerAcceptedWorker(t *testing.T, declared ...bool) (*redispatchFixture, *Registry, *daemonWorkerBackend, daemonproto.WorkerLeaseResult, daemonproto.SchedulerLeaseResult) {
	t.Helper()
	return schedulerAcceptedWorkerWithKind(t, daemonproto.ExternalEffectWorkspaceProject, declared...)
}

func schedulerAcceptedWorkerWithKind(t *testing.T, kind string, declared ...bool) (*redispatchFixture, *Registry, *daemonWorkerBackend, daemonproto.WorkerLeaseResult, daemonproto.SchedulerLeaseResult) {
	t.Helper()
	f, deps, selected := schedulerServiceFixture(t, nil)
	prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(deps.ProjectRoot))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	b, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	// AC 9: explicit undeclared controls retain historical expiry recovery.
	// The shipped/default provider policy stays declared.
	if len(declared) != 0 {
		b.processDrainDeclared = declared[0]
	}
	registration := bindingRegisterParams("scheduler-worker", deps.ProjectRoot)
	registration.Identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel] = kind
	if kind == daemonproto.ExternalEffectWorkspaceTmpdir {
		registration.Identity.Labels[daemonproto.ExternalEffectRuntimeLocatorLabel] = testTmpdirAllocationRoot()
	}
	if _, err = schedulerWorkerCall(t, b.handleRegister, registration); err != nil {
		t.Fatal(err)
	}
	raw, err := schedulerWorkerCall(t, b.handleLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.WorkerRunContractVersion})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := daemonproto.DecodeWorkerLease(raw)
	if err != nil || lease.TaskID != selected.Grant.Item.Key {
		t.Fatalf("worker grant: %+v %v", lease, err)
	}
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	binding := daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref}
	if _, err = schedulerWorkerCall(t, b.handleAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken}); err != nil {
		t.Fatal(err)
	}
	return f, schedulerProjectionRegistry(t, f), b, lease, selected
}
func TestSchedulerProducer_WorkerFeedbackAtomic(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		name := "committed"
		if refuse {
			name = "feedback_refusal_rolls_back"
		}
		t.Run(name, func(t *testing.T) {
			f, r, b, lease, selected := schedulerAcceptedWorker(t)
			if refuse {
				if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_scheduler_feedback BEFORE INSERT ON dispatch_lifecycle_receipts WHEN NEW.effect_kind='scheduler_feedback' BEGIN SELECT RAISE(ABORT,'feedback refused'); END`); err != nil {
					t.Fatal(err)
				}
			}
			ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			binding := daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref}
			_, err := schedulerWorkerCall(t, b.handleFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Reason: executor.ExecutionTimeoutReason})
			if refuse {
				if err == nil {
					t.Fatal("terminal committed despite mandatory feedback refusal")
				}
				var status string
				if err = f.store.DB().QueryRow("SELECT status FROM task_queue WHERE id=?", lease.LeaseToken).Scan(&status); err != nil || status != "leased" {
					t.Fatalf("feedback failure committed queue: %s %v", status, err)
				}
				f.assertLifecycle(t, lease.TaskID, "claimed", "scheduler-worker")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
			raw, _ := json.Marshal(p)
			raw, err = r.HandleRequest(t.Context(), "feedback", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
			if err != nil {
				t.Fatal(err)
			}
			got, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Observations) != 1 || got.Observations[0].Outcome != "fail" || got.Observations[0].Identity.State != "failed" || got.Observations[0].RecoveryHold != "" {
				t.Fatalf("accepted timeout has no exact durable fail feedback: %+v", got)
			}
			var n int
			if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&n); err != nil || n != 1 {
				t.Fatalf("feedback count %d %v", n, err)
			}
			if _, err = schedulerWorkerCall(t, b.handleFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Reason: executor.ExecutionTimeoutReason}); err != nil {
				t.Fatalf("duplicate authorized report: %v", err)
			}
		})
	}
}

func TestSchedulerProducer_WorkerOutcomeKinds(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f, r, b, lease, selected := schedulerAcceptedWorker(t)
			ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			binding := daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref}
			var err error
			switch kind {
			case "complete":
				enterSchedulerWorkerCheckedWork(t, b, lease)
				_, err = schedulerWorkerCall(t, b.handleComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken})
			case "fail":
				_, err = schedulerWorkerCall(t, b.handleFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Reason: "owned native failure"})
			default:
				_, err = schedulerWorkerCall(t, b.handleEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Event: executor.EscalationEvent{Reason: "revision_budget_exhausted", Question: "Which revision should proceed?"}})
			}
			if err != nil {
				t.Fatal(err)
			}
			p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
			raw, _ := json.Marshal(p)
			raw, err = r.HandleRequest(t.Context(), "outcome", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
			if err != nil {
				t.Fatal(err)
			}
			got, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Observations) != 1 || got.Observations[0].Outcome != kind || got.Observations[0].RecoveryHold != "" {
				t.Fatalf("terminal kind lost: %+v", got)
			}
			obs := got.Observations[0]
			var count int
			var receiptRaw []byte
			if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("feedback count=%d %v", count, err)
			}
			if err = f.store.DB().QueryRow("SELECT receipt FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&receiptRaw); err != nil {
				t.Fatal(err)
			}
			feedback, err := daemonproto.DecodeSchedulerDispatchFeedbackReceipt(receiptRaw)
			if err != nil {
				t.Fatal(err)
			}
			attempt := feedback.WorkerGrant.Attempt
			if attempt <= 0 {
				t.Fatalf("invalid feedback attempt: %d", attempt)
				return
			}
			if feedback.Outcome != kind || feedback.Binding != obs.Lifecycle.Binding || feedback.Binding.TaskID != lease.TaskID || feedback.Binding.RunID != lease.Run.RunID || uint64(attempt) != lease.Run.Attempt || feedback.WorkerGrant.LeaseGeneration != lease.LeaseGeneration {
				t.Fatalf("feedback identity lost: %+v %v", feedback, err)
			}
			if kind == "escalate" {
				var raw []byte
				if err = f.store.DB().QueryRow("SELECT event_json FROM pending_escalations WHERE task_id=?", lease.TaskID).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var event executor.EscalationEvent
				if err = json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
				if event.TaskID != lease.TaskID || event.Question != "Which revision should proceed?" {
					t.Fatalf("pause/question changed: %+v", event)
				}
				f.assertLifecycle(t, lease.TaskID, "escalated", "")
			}
			// Retained receipts, not queue pruning or current task status, retain the
			// exact complete/escalate distinction for a cold host.
			if _, err = f.store.DB().Exec("DELETE FROM task_queue WHERE run_id=?", lease.Run.RunID); err != nil {
				t.Fatal(err)
			}
			raw, _ = json.Marshal(p)
			raw, err = schedulerProjectionRegistry(t, f).HandleRequest(t.Context(), "after-prune", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
			if err != nil {
				t.Fatal(err)
			}
			cold, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
			if err != nil || len(cold.Observations) != 1 || cold.Observations[0].Outcome != kind || cold.Observations[0].RecoveryHold != "" {
				t.Fatalf("pruning erased terminal receipt: %+v %v", cold, err)
			}
		})
	}
}
