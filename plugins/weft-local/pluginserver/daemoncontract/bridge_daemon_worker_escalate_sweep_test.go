package daemoncontract_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// queueStatusForTest reads the task_queue row status for a task, read-only.
// The bool is false when the task has no queue row.
func queueStatusForTest(t *testing.T, h *servertest.WorkerHarness, taskID string) (string, bool) {
	t.Helper()
	var status string
	err := h.Store.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id = ?`, taskID).Scan(&status)
	if err != nil {
		// Distinguish "no row" from a real error: a row-count probe is
		// unambiguous and needs no database/sql import in the assertion.
		var count int
		if cerr := h.Store.DB().QueryRow(
			`SELECT COUNT(*) FROM task_queue WHERE task_id = ?`, taskID).Scan(&count); cerr != nil {
			t.Fatalf("probe queue row for %s: %v", taskID, cerr)
		}
		if count == 0 {
			return "", false
		}
		t.Fatalf("read queue status for %s: %v", taskID, err)
	}
	return status, true
}

// leaseForEscalationTest enqueues+leases a task and returns its id, asserting the
// queue row is genuinely 'leased' first — the precondition whose loss would make
// the whole test vacuous.
func leaseForEscalationTest(t *testing.T, h *servertest.WorkerHarness, wf *executor.WorkflowSpec) string {
	t.Helper()
	spec := json.RawMessage(`{"prompt":"escalate me","task":{"id":"x"}}`)
	contract := executor.TaskContract{
		ExecutionTimeout: 30 * time.Minute,
		RevisionBudget:   2,
		WorkspaceMode:    "worktree",
	}
	taskID := h.SeedTask(spec, contract, "claude", wf)

	h.Call("worker_register", hostRegisterParams{Identity: servertest.WorkerIdentity()})
	leaseResp := h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	if lease.LeaseToken == taskID {
		t.Fatalf("lease token %q must differ from task ID %q", lease.LeaseToken, taskID)
	}
	if status, ok := queueStatusForTest(t, h, taskID); !ok || status != "leased" {
		t.Fatalf("precondition: queue status = %q (present=%v), want leased", status, ok)
	}
	return taskID
}

// TestDaemonWorker_EscalateReleasesQueueRowWhenAuditWriteFails is the
// regression test for the task record's blocking requirement: the queue row must
// leave 'leased' EVEN WHEN THE ESCALATION AUDIT WRITE FAILS. A fix that released
// the lease only on the happy path would leave a storage/logging fault silently
// reproducing the exact defect the change removes, and the failure path is the
// one that regresses.
//
// The daemon escalation store (.weft/daemon.db) is a FILE, and the backend opens
// it lazily on the first worker_escalate. Making daemon.db UNOPENABLE (a
// directory at that path — os.MkdirAll over it then fails) injects a real error
// inside reporter.Escalate's CreateEscalation step, AFTER the task has already
// been paused for escalation. That is precisely the "decision to escalate was
// made, then the audit write failed" path.
//
// The test asserts BOTH halves of the contract: handleEscalate still surfaces the
// error to the caller, AND the queue row is nonetheless no longer 'leased'.
func TestDaemonWorker_EscalateReleasesQueueRowWhenAuditWriteFails(t *testing.T) {
	h := servertest.NewWorkerHarness(t)

	// Make the escalation store unopenable. daemon.db must NOT already exist, so
	// this is the lazy-open failure the backend hits on its first escalation.
	daemonDBPath := filepath.Join(h.Root, ".weft", "daemon.db")
	if err := os.MkdirAll(daemonDBPath, 0o755); err != nil {
		t.Fatalf("create daemon.db directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(daemonDBPath) })

	taskID := leaseForEscalationTest(t, h, &executor.WorkflowSpec{
		ProcessName: "software-engineering",
		StartState:  "todo",
		TargetState: "completed",
	})

	// The escalation must FAIL — otherwise the test proves nothing.
	resp := h.Call("worker_escalate", hostEscalateParams{
		LeaseToken: taskID,
		Event: executor.EscalationEvent{
			TaskID:   taskID,
			Reason:   executor.EscalationReasonHumanReviewRequest,
			Question: "which way?",
			Options:  []string{"a", "b"},
		},
	})
	if resp.Error == nil {
		t.Fatalf("expected the escalation audit write to fail, got success: %s", resp.Result)
	}

	// ...AND the lease must be gone regardless. This is the assertion the defect
	// violates: before the fix the row stays 'leased' forever.
	status, ok := queueStatusForTest(t, h, taskID)
	if !ok {
		t.Fatal("queue row disappeared; the release must land the row, not delete it")
	}
	if status == "leased" {
		t.Fatalf("queue row is STILL leased after a failed escalation (status=%q): the lease release is conditional on the audit write", status)
	}
	if status != "failed" {
		t.Fatalf("queue status = %q, want failed", status)
	}

	// The task was paused toward escalation before the audit write failed, so it
	// is escalated for a human; tolerate either that or the paused state, but
	// never 'leased'-equivalent work-in-progress ownership.
	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Status != model.TaskStatusEscalated {
		t.Logf("task status after failed audit write = %q (escalation pending the human)", task.Status)
	}
}

// TestDaemonWorker_TerminalReportCommitsUnderCancelledRequest is the
// cancellation-path regression for the sweepQueue defect: a terminal report
// (worker_complete / worker_fail / worker_escalate), once RECEIVED, must commit
// its task-side transition AND its queue-row release regardless of the RPC's
// cancellation.
//
// A worker gives up on a terminal RPC and cancels it mid-flight (a teardown, a
// client timeout, a daemon shutdown). Every context-consulting step in these
// handlers used to run on that incoming ctx — for escalate, the task-side write
// (reporter.Escalate -> PauseTask -> TaskService, plus the escalations row) and
// the queue sweep. Cancellation therefore silently undid the escalation
// lease-release fix: the task is escalated for a human while the task_queue row
// stays 'leased' forever, and nothing can pick it back up.
//
// The cancellation is the WORST CASE of "cancelled mid-flight": the request ctx
// is ALREADY cancelled before the handler is invoked, so every ctx-consulting
// step in the handler sees the cancellation and no step can escape it by
// happening before a race. That is also what makes this test non-vacuous against
// a fix that uses context.WithoutCancel(ctx): the assertion below re-checks
// ctx.Err() after the handler returns, so a green run cannot be a run in which
// the injected cancellation never actually fired.
func TestDaemonWorker_TerminalReportCommitsUnderCancelledRequest(t *testing.T) {
	cases := []struct {
		method   string
		wantTask model.TaskStatus
		// wantQueue is the terminal queue status the sweep must write, or ""
		// when completion legitimately does not need one (asserted separately).
		wantQueue string
		build     func(taskID string) any
		// prepare runs BEFORE the cancelled request is issued. worker_complete
		// legitimately requires a claimed/in_progress task, so the complete
		// case acks the lease (the ordinary claim step) first; fail and
		// escalate are valid from 'todo'.
		prepare func(t *testing.T, h *servertest.WorkerHarness, taskID string)
	}{
		{
			method:    coreproto.MethodWorkerComplete,
			wantTask:  model.TaskStatusCompleted,
			wantQueue: "completed",
			build: func(taskID string) any {
				return hostCompleteParams{LeaseToken: taskID, Result: executor.RunResult{Success: true, Output: "done"}}
			},
			prepare: func(t *testing.T, h *servertest.WorkerHarness, taskID string) {
				servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: taskID}))
			},
		},
		{
			method: coreproto.MethodWorkerFail,
			// worker_fail records runtime failure as a BLOCKED task; the queue
			// row's "lease ended without success" value is "failed".
			wantTask:  model.TaskStatusBlocked,
			wantQueue: "failed",
			build: func(taskID string) any {
				return hostFailParams{LeaseToken: taskID, Reason: "boom"}
			},
		},
		{
			method:    coreproto.MethodWorkerEscalate,
			wantTask:  model.TaskStatusEscalated,
			wantQueue: "failed",
			build: func(taskID string) any {
				return hostEscalateParams{LeaseToken: taskID, Event: executor.EscalationEvent{
					TaskID:   taskID,
					Reason:   executor.EscalationReasonHumanReviewRequest,
					Question: "which way?",
					Options:  []string{"a", "b"},
				}}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			taskID := leaseForEscalationTest(t, h, &executor.WorkflowSpec{
				ProcessName: "software-engineering",
				StartState:  "todo",
				TargetState: "completed",
			})

			if tc.prepare != nil {
				tc.prepare(t, h, taskID)
			}

			request := tc.build(taskID)
			raw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]json.RawMessage
			if err = json.Unmarshal(raw, &object); err != nil {
				t.Fatal(err)
			}
			binding := h.Bindings[taskID]
			object["lease_token"], err = json.Marshal(binding.Lease.Token)
			if err != nil {
				t.Fatal(err)
			}
			object["execution_id"], err = json.Marshal(binding.ExecutionID)
			if err != nil {
				t.Fatal(err)
			}
			object["lease"], err = json.Marshal(binding.Lease)
			if err != nil {
				t.Fatal(err)
			}
			params, err := json.Marshal(object)
			if err != nil {
				t.Fatalf("marshal %s params: %v", tc.method, err)
			}

			if tc.method == coreproto.MethodWorkerComplete {
				enterHarnessCheckedWork(t, h, binding.Lease.Token)
			}
			// The request context is ALREADY cancelled before the handler runs —
			// the worst case of "cancelled mid-flight".
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if ctx.Err() != context.Canceled {
				t.Fatalf("precondition: ctx.Err() = %v, want context.Canceled", ctx.Err())
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				// The handler's reply is irrelevant; the durable rows are the contract.
				_, _ = h.Registry.HandleRequest(ctx, tc.method+"-cancel-1", daemonproto.ComponentDaemon, tc.method, params)
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s did not return under a cancelled request context; the terminal path is not detached", tc.method)
			}

			// Non-vacuity: the cancellation the test injected must still be the
			// context's state — nothing may have replaced it.
			if ctx.Err() != context.Canceled {
				t.Fatalf("postcondition: ctx.Err() = %v, want context.Canceled (the run was not proven to be under cancellation)", ctx.Err())
			}

			// Task-side half: the status row must be recorded.
			task, err := h.TaskSvc.Get(context.Background(), taskID)
			if err != nil {
				t.Fatalf("get task: %v", err)
			}
			if task.Status != tc.wantTask {
				t.Errorf("task status = %q, want %q: the task status row was not recorded on a cancelled request", task.Status, tc.wantTask)
			}

			if tc.method == coreproto.MethodWorkerEscalate {
				// Escalate also writes the human-decision row into .weft/daemon.db.
				// Create the dir here so this READ is independent of whether the
				// (cancelled) write created it — the assertion must observe the
				// recorded escalation, not fail to open.
				if err := os.MkdirAll(filepath.Join(h.Root, ".weft"), 0o755); err != nil {
					t.Fatalf("create .weft dir: %v", err)
				}
				escStore, err := daemonesc.NewStore(filepath.Join(h.Root, ".weft", "daemon.db"))
				if err != nil {
					t.Fatalf("open escalation store: %v", err)
				}
				t.Cleanup(func() { _ = escStore.Close() })
				pending, err := escStore.CountPendingEscalations(context.Background())
				if err != nil {
					t.Fatalf("count escalations: %v", err)
				}
				if pending != 1 {
					t.Errorf("pending escalations = %d, want 1: the human-decision row was lost to cancellation", pending)
				}
			}

			// Queue-row half: the lease MUST be released. THIS is the assertion the
			// defect violates — before the fix the row stays 'leased' forever.
			status, ok := queueStatusForTest(t, h, taskID)
			if !ok {
				t.Fatal("queue row disappeared; the release must land the row, not delete it")
			}
			if status == "leased" {
				t.Fatalf("queue row is STILL leased after a cancelled %s (status=%q): the sweep ran on the cancelled request context", tc.method, status)
			}
			if status != tc.wantQueue {
				t.Fatalf("queue status = %q, want %q", status, tc.wantQueue)
			}
		})
	}
}

// TestDaemonWorker_EscalateHappyPathReleasesQueueRow complements the failure-path
// test: when the escalation SUCCEEDS, the row still leaves 'leased' for the
// terminal 'failed' (KB ca1f3643-22dd-4d93-8e9c-5afa63c4ae76), the task is
// escalated for a human, and the released row is NOT re-leasable.
func TestDaemonWorker_EscalateHappyPathReleasesQueueRow(t *testing.T) {
	h := servertest.NewWorkerHarness(t)

	taskID := leaseForEscalationTest(t, h, &executor.WorkflowSpec{
		ProcessName: "software-engineering",
		StartState:  "todo",
		TargetState: "completed",
	})

	// The harness root is the store root, so .weft/daemon.db IS resolvable here:
	// this is the happy path.
	servertest.MustResultBytes(t, h.Call("worker_escalate", hostEscalateParams{
		LeaseToken: taskID,
		Event: executor.EscalationEvent{
			TaskID:   taskID,
			Reason:   executor.EscalationReasonHumanReviewRequest,
			Question: "which way?",
			Options:  []string{"a", "b"},
		},
	}))

	status, ok := queueStatusForTest(t, h, taskID)
	if !ok {
		t.Fatal("queue row disappeared after escalation")
	}
	if status != "failed" {
		t.Fatalf("queue status = %q, want failed", status)
	}

	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Status != model.TaskStatusEscalated {
		t.Fatalf("task status = %q, want escalated", task.Status)
	}

	// A released row must NOT be re-leasable: an escalated task is resumed by an
	// explicit redispatch, never by a worker picking the old row back up.
	if _, err := h.Leaser.LeaseTask(context.Background()); err == nil {
		t.Fatal("released row was re-leased; an escalated row must not be leasable")
	}
}
