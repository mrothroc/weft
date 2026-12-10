package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// The successful terminal RPC is the commit barrier. Omitting the subsequent
// unlock models killing the worker after observing escalation, before its
// deferred unlock. All writes use production handlers and a real SQLite store.
func TestDaemonWorker_RedispatchAfterEscalationBeforeUnlock(t *testing.T) {
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	for _, name := range []string{"unlock_before_restart_control", "crash_before_unlock", "terminal_committed_then_lease_loss_no_unlock"} {
		unlockFirst := name == "unlock_before_restart_control"
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store, root := newEscalateCrashStore(t)
			mutationAudit := newExecutionMutationAudit()
			old := mutationAudit.track(t, newEscalateCrashBackend(t, store, root, false))
			clock := &renewalClock{now: time.Now().UTC()}
			register := func(b *daemonWorkerBackend, id string) {
				t.Helper()
				redispatchRaceMustCall(t, b.handleRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{
					WorkerID: id, Engines: []string{"codex"}, MaxParallel: 1,
					Labels: map[string]string{worker.ProjectRootLabel: root},
				}})
				if err := b.ownerLeaser().ConfigureLeaseClock(5*time.Minute, clock.read); err != nil {
					t.Fatal(err)
				}
			}
			register(old, "old-worker")
			project, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "redispatch unlock race"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := old.snapshotBinding().taskSvc.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "resume after escalation", Status: string(model.TaskStatusTodo)})
			if err != nil {
				t.Fatal(err)
			}
			payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"prompt":"resume"}`), RequiredEngine: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			enqueue := func() {
				t.Helper()
				if err := old.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RawPayload: payload}); err != nil {
					t.Fatal(err)
				}
			}
			lease := func(b *daemonWorkerBackend) coreproto.WorkerLeaseResult {
				t.Helper()
				var result coreproto.WorkerLeaseResult
				if err := json.Unmarshal(redispatchRaceMustCall(t, b.handleLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}), &result); err != nil {
					t.Fatal(err)
				}
				if result.TaskID != task.ID || result.RequiredEngine != "codex" || result.ExecutionID == "" || result.LeaseGeneration == "" {
					t.Fatal("lease did not capture this task, execution, generation and engine")
				}
				redispatchRaceMustCall(t, b.handleRenew, redispatchRaceBinding(result))
				return result
			}
			lock := func(l coreproto.WorkerLeaseResult, id string) daemonproto.LockParams {
				return daemonproto.LockParams{WorkerExecutionBinding: redispatchRaceBinding(l), TaskID: task.ID, LockerID: id}
			}
			audit := func(b *daemonWorkerBackend, l coreproto.WorkerLeaseResult, id string) {
				redispatchRaceMustCall(t, b.handleGateEvaluation, daemonproto.WorkerGateEvaluationParams{
					WorkerExecutionBinding: redispatchRaceBinding(l), Record: executor.GateEvaluationRecord{
						SchemaVersion: 1, EvaluationID: id, TaskID: task.ID, Engine: "codex", GateName: "unserved_gate",
						Attempt: 1, Outcome: "unavailable", PolicyAction: "escalate", UnavailabilityClass: "unresolved", UnavailableReason: "not_registered",
					},
				})
			}
			escalate := func(b *daemonWorkerBackend, l coreproto.WorkerLeaseResult) {
				redispatchRaceMustCall(t, b.handleEscalate, coreproto.WorkerEscalateParams{
					WorkerExecutionBinding: redispatchRaceBinding(l), LeaseToken: l.LeaseToken,
					Event: executor.EscalationEvent{TaskID: task.ID, Reason: executor.EscalationReasonGateUnavailable, Question: "gate unavailable"},
				})
			}
			plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			reads := NewRegistry()
			RegisterPluginHandlers(reads, plugin)
			if _, err := RegisterDaemonDispatchMCPHandlers(reads, plugin); err != nil {
				t.Fatal(err)
			}
			read := func(method string) json.RawMessage {
				t.Helper()
				params := map[string]any{"task_id": task.ID}
				if method == "list_queue" {
					params["all_projects"] = true
				}
				return redispatchRaceMustCall(t, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
					return reads.HandleRequest(ctx, method, "tasks", method, raw)
				}, params)
			}
			readTask := func() model.Task {
				t.Helper()
				var result model.Task
				if err := json.Unmarshal(read("get"), &result); err != nil {
					t.Fatal(err)
				}
				if result.ID != task.ID {
					t.Fatal("public task read did not return this task")
				}
				return result
			}
			assertAudits := func(want int) {
				t.Helper()
				var result struct {
					Count int `json:"total_count"`
				}
				if err := json.Unmarshal(read("list_gate_evaluations"), &result); err != nil {
					t.Fatal(err)
				}
				if result.Count != want {
					t.Fatalf("public gate audit count=%d, want %d", result.Count, want)
				}
			}
			assertQueue := func(oldID, newID string, successorTerminal bool) {
				t.Helper()
				raw := read("list_queue")
				var page struct {
					Items []struct {
						ID           string `json:"queue_id"`
						State        string `json:"state"`
						TerminalKind string `json:"terminal_kind"`
					} `json:"items"`
				}
				if err := json.Unmarshal(raw, &page); err != nil {
					t.Fatal(err)
				}
				wantRows := 1
				if newID != "" {
					wantRows = 2
				}
				if len(page.Items) != wantRows {
					t.Fatalf("unexpected public dispatch count: %s", raw)
				}
				for _, row := range page.Items {
					terminal := row.ID == oldID || row.ID == newID && successorTerminal
					if row.ID != oldID && row.ID != newID || terminal && (row.State != "terminal" || row.TerminalKind != "failed") || !terminal && row.State != "leased" {
						t.Fatalf("unexpected public dispatch state: %s", raw)
					}
				}
			}
			enqueue()
			first := lease(old)
			redispatchRaceMustCall(t, old.handleExecutionLock, lock(first, "old-worker"))
			redispatchRaceMustCall(t, old.handleAck, daemonproto.LeaseTokenParams{WorkerExecutionBinding: redispatchRaceBinding(first), LeaseToken: first.LeaseToken})
			audit(old, first, "first-evaluation")
			escalate(old, first)
			// No old-worker operation can run beyond this barrier unless the
			// control explicitly delivers the deferred unlock below.
			observed := readTask()
			if observed.Status != model.TaskStatusEscalated || observed.LockedBy != "" && observed.LockedBy != "old-worker" {
				t.Fatalf("commit barrier not reached: status=%s locked_by=%q", observed.Status, observed.LockedBy)
			}
			assertAudits(1)
			assertQueue(first.LeaseToken, "", false)
			t.Logf("terminal commit barrier: status=%s locked_by=%s queue=%s", observed.Status, observed.LockedBy, read("list_queue"))
			if name == "terminal_committed_then_lease_loss_no_unlock" {
				redispatchRaceMustCall(t, old.handleLeaseLost, coreproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: first.ExecutionID, TaskID: task.ID, Lease: *redispatchRaceBinding(first).Lease, Reason: executor.LeaseLossRenewalRefused}})
				old.mu.Lock()
				lost := old.executions[first.ExecutionID].lost
				old.mu.Unlock()
				if lost != executor.LeaseLossRenewalRefused {
					t.Fatal("old execution loss was not recorded")
				}
			}
			t.Cleanup(func() { assertExecutionMutationGatesEmpty(t, mutationAudit) })
			if unlockFirst {
				redispatchRaceMustCall(t, old.handleExecutionUnlock, lock(first, "old-worker"))
			}
			// Seed the legacy worker acquisition under test through the typed service;
			// tokenless dispatch RPCs are now mandatory refusal stubs.
			if _, err := old.snapshotBinding().taskSvc.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "legacy worker fixture retry", Force: true, ClaimedBy: daemonproto.RedispatchClaimant}); err != nil {
				t.Fatal(err)
			}
			enqueue()
			next := mutationAudit.track(t, newEscalateCrashBackend(t, store, root, false))
			register(next, "restarted-worker")
			resumed := lease(next)
			if resumed.LeaseToken == first.LeaseToken {
				t.Fatal("redispatch reused terminal dispatch row instead of creating a new row")
			}
			_, lockErr := next.handleExecutionLock(ctx, redispatchRaceJSON(t, lock(resumed, "restarted-worker")))
			if lockErr != nil {
				var protocol *transport.ProtocolError
				if !errors.As(lockErr, &protocol) || protocol.Code != "CONFLICT" || protocol.Message != "completion lock belongs to an unconfirmed acquisition" {
					t.Fatalf("different mechanism at resumed lock: %v", lockErr)
				}
				// Exercise the loop's cancel/decline compensation, then re-grant
				// at an explicit clock transition, without waiting for lease TTL.
				redispatchRaceMustCall(t, next.handleLeaseLost, coreproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{
					ExecutionID: resumed.ExecutionID, TaskID: task.ID, Lease: *redispatchRaceBinding(resumed).Lease, Reason: executor.LeaseLossCancelled,
				}})
				redispatchRaceMustCall(t, next.handleDecline, redispatchRaceBinding(resumed))
				clock.advance(time.Millisecond)
				retry := lease(next)
				if retry.LeaseToken != resumed.LeaseToken || retry.LeaseGeneration == resumed.LeaseGeneration || retry.ExecutionID == resumed.ExecutionID {
					t.Fatal("decline did not re-grant the same row with a new acquisition")
				}
				_, retryErr := next.handleExecutionLock(ctx, redispatchRaceJSON(t, lock(retry, "restarted-worker")))
				if !errors.As(retryErr, &protocol) || protocol.Code != "CONFLICT" || protocol.Message != "completion lock belongs to an unconfirmed acquisition" {
					t.Fatalf("retry did not repeat stale-lock refusal: %v", retryErr)
				}
				observed = readTask()
				assertAudits(1)
				assertQueue(first.LeaseToken, resumed.LeaseToken, false)
				if observed.Status != model.TaskStatusInProgress || observed.ClaimedBy != daemonproto.RedispatchClaimant || observed.LockedBy != "old-worker" {
					t.Fatal("refusal did not preserve the reopened reservation and old lock")
				}
				t.Logf("refusal survives decline/re-grant: status=%s claimed_by=%s locked_by=%s queue=%s audits=%s", observed.Status, observed.ClaimedBy, observed.LockedBy, read("list_queue"), read("list_gate_evaluations"))
				t.Fatalf("resumed admission stranded by retired completion lock: %s: %s; old dispatch failed, successor leased, gate audits 1->1", protocol.Code, protocol.Message)
			}
			if got := readTask().ClaimedBy; got != "restarted-worker" {
				t.Fatalf("lock did not adopt redispatch claim: %q", got)
			}
			audit(next, resumed, "resumed-evaluation")
			escalate(next, resumed)
			assertAudits(2)
			assertQueue(first.LeaseToken, resumed.LeaseToken, true)
			if got := readTask().Status; got != model.TaskStatusEscalated {
				t.Fatalf("resumed attempt did not settle: %s", got)
			}
		})
	}
}

func redispatchRaceBinding(l coreproto.WorkerLeaseResult) coreproto.WorkerExecutionBinding {
	return coreproto.WorkerExecutionBinding{ExecutionID: l.ExecutionID, Lease: &executor.LeaseRef{Token: l.LeaseToken, Generation: l.LeaseGeneration}}
}

func redispatchRaceJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func redispatchRaceMustCall(t *testing.T, handler func(context.Context, json.RawMessage) (json.RawMessage, error), params any) json.RawMessage {
	t.Helper()
	raw, err := handler(context.Background(), redispatchRaceJSON(t, params))
	if err != nil {
		t.Fatalf("unexpected handler refusal: %v", err)
	}
	return raw
}

func TestDaemonWorker_RegrantAfterUncommittedRun(t *testing.T) {
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	for _, arm := range []string{"mid_run_crash", "undeliverable_terminal_report"} {
		for _, successorID := range []string{"worker", "replacement-worker"} {
			t.Run(arm+"/"+successorID, func(t *testing.T) {
				f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
				f.lock()
				clock := &renewalClock{now: time.Now().UTC()}
				if err := f.b.ownerLeaser().ConfigureLeaseClock(5*time.Second, clock.read); err != nil {
					t.Fatal(err)
				}
				redispatchRaceMustCall(t, f.b.handleRenew, redispatchRaceBinding(f.lease))
				record := func(b *daemonWorkerBackend, l coreproto.WorkerLeaseResult, id string) {
					t.Helper()
					redispatchRaceMustCall(t, b.handleGateEvaluation, daemonproto.WorkerGateEvaluationParams{
						WorkerExecutionBinding: redispatchRaceBinding(l), Record: executor.GateEvaluationRecord{
							SchemaVersion: 1, EvaluationID: id, TaskID: f.taskID, Engine: "codex", GateName: "execution_gate", Attempt: 1, Outcome: "pass", Passed: true,
						},
					})
				}
				record(f.b, f.lease, "holder-evaluation")
				if arm == "undeliverable_terminal_report" {
					f.b.store = &terminalTransactionStore{Store: f.store, rollback: true}
					if err := f.report(context.Background(), "complete"); err == nil {
						t.Fatal("undeliverable report unexpectedly committed")
					}
					f.b.store = f.store
				}
				before := f.task()
				if (before.Status != model.TaskStatusClaimed && before.Status != model.TaskStatusInProgress) || before.LockedBy != "worker" || !f.capture().lockHeld {
					t.Fatalf("old acquisition did not retain its uncommitted lock: %+v", before)
				}
				var oldQueue struct {
					Items []struct {
						ID    string `json:"queue_id"`
						State string `json:"state"`
					} `json:"items"`
				}
				if err := json.Unmarshal(f.read("list_queue"), &oldQueue); err != nil {
					t.Fatal(err)
				}
				if len(oldQueue.Items) != 1 || oldQueue.Items[0].ID != f.lease.LeaseToken || oldQueue.Items[0].State != "leased" {
					t.Fatalf("old queue is not still leased: %s", f.read("list_queue"))
				}
				// No terminal commit, unlock, decline, loss report or redispatch follows.
				// This fixture has no managed worktree. Preserve ordinary expiry requeue.
				if _, err := f.store.DB().Exec("UPDATE task_queue SET external_effect_recovery_state='out_of_scope' WHERE id=?", f.lease.LeaseToken); err != nil {
					t.Fatal(err)
				}
				// Advance exactly to expiry, then acquire the same dispatch through a fresh backend.
				clock.advance(5 * time.Second)
				next := f.backend(successorID)
				if err := next.ownerLeaser().ConfigureLeaseClock(5*time.Second, clock.read); err != nil {
					t.Fatal(err)
				}
				var resumed coreproto.WorkerLeaseResult
				if err := json.Unmarshal(redispatchRaceMustCall(t, next.handleLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}), &resumed); err != nil {
					t.Fatal(err)
				}
				if resumed.TaskID != f.taskID || resumed.LeaseToken != f.lease.LeaseToken || resumed.LeaseGeneration == f.lease.LeaseGeneration || resumed.ExecutionID == f.lease.ExecutionID {
					t.Fatalf("expiry did not re-grant this dispatch with a new acquisition: %+v", resumed)
				}
				t.Logf("expiry/re-grant barrier: task=%s queue=%s old_generation=%s new_generation=%s", f.read("get"), f.read("list_queue"), f.lease.LeaseGeneration, resumed.LeaseGeneration)
				_, err := next.handleExecutionLock(context.Background(), redispatchRaceJSON(t, f.lockParams(resumed, successorID)))
				if err != nil {
					var protocol *transport.ProtocolError
					if !errors.As(err, &protocol) || protocol.Code != "CONFLICT" || protocol.Message != "completion lock belongs to an unconfirmed acquisition" {
						t.Fatalf("different successor admission failure: %v", err)
					}
					prefix := "mid-run crash"
					if arm == "undeliverable_terminal_report" {
						prefix = "undeliverable terminal report"
					}
					t.Fatalf("%s stranded successor admission: %s: %s", prefix, protocol.Code, protocol.Message)
				}
				if got := f.task().ClaimedBy; got != successorID {
					t.Fatalf("successor did not acquire task claim: %q", got)
				}
				record(next, resumed, "successor-evaluation")
				f.b, f.lease = next, resumed
				f.enterCheckedWork()
				if err := f.report(context.Background(), "complete"); err != nil {
					t.Fatal(err)
				}
				var audits struct {
					Count int `json:"total_count"`
				}
				if err := json.Unmarshal(f.read("list_gate_evaluations"), &audits); err != nil {
					t.Fatal(err)
				}
				if audits.Count != 2 {
					t.Fatalf("gate audit count=%d, want 2", audits.Count)
				}
				var page struct {
					Items []struct {
						ID         string `json:"queue_id"`
						State      string `json:"state"`
						Kind       string `json:"terminal_kind"`
						Holder     string `json:"lease_holder"`
						LeasedAt   string `json:"leased_at"`
						TerminalAt string `json:"terminal_at"`
					} `json:"items"`
				}
				if err := json.Unmarshal(f.read("list_queue"), &page); err != nil {
					t.Fatal(err)
				}
				if len(page.Items) != 1 || page.Items[0].ID != resumed.LeaseToken || page.Items[0].State != "terminal" || page.Items[0].Kind != "completed" || page.Items[0].Holder != successorID || page.Items[0].LeasedAt == "" || page.Items[0].TerminalAt == "" {
					t.Fatalf("successor terminal queue receipt missing: %s", f.read("list_queue"))
				}
				if task := f.task(); task.Status != model.TaskStatusCompleted || task.LockedBy != "" {
					t.Fatalf("successor did not settle and release lock: %+v", task)
				}
			})
		}
	}
}
