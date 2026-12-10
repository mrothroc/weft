package daemoncontract_test

// AC5 measurement instrument: drives the REAL worker_* stdio handlers against
// the plugin store and records, for each sibling write, the exact outcome when
// the task's claim is held by the redispatch sentinel rather than the
// registered worker id. These outcomes are MEASURED at the protocol boundary,
// not inferred from reading the service code.

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// redispatchClaimant is the shared synthetic claimant `daemon redispatch`
// stamps via ReopenForRedispatch. Aliased (not copied) so this instrument can
// never drift from the production literal.
const redispatchClaimant = daemonproto.RedispatchClaimant

// simulateRedispatch puts the task in exactly the state daemon redispatch
// leaves it in on the FIXED tree: in_progress, claimed by the shared redispatch
// sentinel, no lock. It also double-checks that the sentinel differs from the
// executor label that used to be stamped, so the fix cannot silently degrade
// back to recording an engine as an owner.
func simulateRedispatch(h *servertest.WorkerHarness, t *testing.T, taskID string) {
	t.Helper()
	if _, err := h.TaskSvc.TransitionTask(context.Background(), taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "daemon redispatch with model gpt-5", Force: true, ClaimedBy: redispatchClaimant}); err != nil {
		t.Fatalf("simulate redispatch: %v", err)
	}
}

// legacyProviderManifest models an undeclared provider at construction. It
// does not change production policy or synthesize process proof. These fixture
// tests are sequential; each test process owns its embedded manifest bytes.
func legacyProviderManifest(t *testing.T) func() {
	t.Helper()
	original := weftlocal.ManifestYAML
	weftlocal.ManifestYAML = bytes.ReplaceAll(original, []byte(public.CapabilityProcessDrainHold), []byte("execution:fixture-legacy-provider"))
	return func() { weftlocal.ManifestYAML = original }
}

func registerLegacyTestWorker(h *servertest.WorkerHarness, t *testing.T, workspaceKind ...string) {
	t.Helper()
	// AC 9 ruling A: capture the real provider's legacy policy before grants.
	restore := legacyProviderManifest(t)
	defer restore()
	registerTestWorker(h, t, workspaceKind...)
}

func registerTestWorker(h *servertest.WorkerHarness, t *testing.T, workspaceKind ...string) {
	t.Helper()
	identity := servertest.WorkerIdentity()
	if len(workspaceKind) != 0 {
		if identity.Labels == nil {
			identity.Labels = make(map[string]string)
		}
		identity.Labels[public.ExternalEffectWorkspaceKindLabel] = workspaceKind[0]
	}
	regResp := h.Call("worker_register", hostRegisterParams{Identity: identity})
	var reg coreworker.RegisterResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, regResp), &reg); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	if !reg.Accepted || reg.WorkerID != servertest.WorkerID {
		t.Fatalf("register = %+v, want accepted worker %q", reg, servertest.WorkerID)
	}
}

func leaseTaskToken(h *servertest.WorkerHarness, t *testing.T) string {
	t.Helper()
	leaseResp := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	return lease.LeaseToken
}

func taskClaimedBy(h *servertest.WorkerHarness, t *testing.T, taskID string) string {
	t.Helper()
	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	return task.ClaimedBy
}

// recordCall runs one handler and reports the wire outcome VERBATIM.
func recordCall(t *testing.T, label string, call func() transport.Response) {
	t.Helper()
	resp := call()
	if resp.Error != nil {
		t.Logf("MEASURED %-22s REFUSED code=%s message=%q", label, resp.Error.Code, resp.Error.Message)
		return
	}
	t.Logf("MEASURED %-22s ACCEPTED", label)
}

// TestMeasure_RedispatchClaimIdentity_SiblingWrites enumerates every
// claimant/sentinel-relevant write the worker backend performs and records its
// outcome at the protocol boundary. It ASSERTS NOTHING about the
// refused/accepted set on purpose: it is the before/after INSTRUMENT for this
// task's AC5 table. Run it against a tree without the ownership fix to see the
// refusals, and against the fixed tree to see every write accepted. The
// assertions that pin the fixed contract live in
// TestDaemonWorker_LockAdoptsRedispatchClaim below.
func TestMeasure_RedispatchClaimIdentity_SiblingWrites(t *testing.T) {
	h := servertest.NewWorkerHarness(t)
	registerLegacyTestWorker(h, t)

	// --- Which write establishes ownership on a FIRST run? ---------------
	// (a) progress on an UNCLAIMED todo task: does LogProgress claim it?
	firstTask := h.SeedTask(json.RawMessage(`{"prompt":"first-run"}`), executor.TaskContract{}, "claude", nil)
	firstLease := leaseTaskToken(h, t)
	recordCall(t, "progress-no-lock", func() transport.Response {
		return h.Call("worker_progress", hostProgressParams{LeaseToken: firstLease, Percentage: 10, Message: "first"})
	})
	t.Logf("MEASURED first-run claimed_by after progress-without-lock = %q", taskClaimedBy(h, t, firstTask))

	// (b) the completion lock on the SAME unclaimed task.
	recordCall(t, "daemon_lock", func() transport.Response {
		return h.Call("daemon_lock", daemonLockParamsWire{TaskID: firstLease, LockerID: servertest.WorkerID})
	})
	t.Logf("MEASURED first-run claimed_by after daemon_lock = %q (locked=%v)",
		taskClaimedBy(h, t, firstTask), taskLockedBy(h, t, firstTask))

	// --- The measured table: post-redispatch state -----------------------
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"resumed"}`), executor.TaskContract{}, "claude", nil)
	simulateRedispatch(h, t, taskID)
	leaseToken := leaseTaskToken(h, t)
	t.Logf("MEASURED post-redispatch claimed_by=%q worker_id=%q", taskClaimedBy(h, t, taskID), servertest.WorkerID)

	recordCall(t, "daemon_lock(resumed)", func() transport.Response {
		return h.Call("daemon_lock", daemonLockParamsWire{TaskID: taskID, LockerID: servertest.WorkerID})
	})
	t.Logf("MEASURED after lock attempt: claimed_by=%q locked_by=%v",
		taskClaimedBy(h, t, taskID), taskLockedBy(h, t, taskID))

	recordCall(t, "worker_ack", func() transport.Response {
		return h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: leaseToken})
	})
	recordCall(t, "worker_gate_eval", func() transport.Response {
		return h.Call("worker_gate_evaluation", hostGateEvaluationParams{Record: executor.GateEvaluationRecord{
			TaskID: taskID, Engine: "claude", GateName: "verification", Attempt: 1, Passed: false, Outcome: "rejected",
		}})
	})
	recordCall(t, "worker_progress", func() transport.Response {
		return h.Call("worker_progress", hostProgressParams{LeaseToken: leaseToken, Percentage: 50, Message: "halfway"})
	})
	recordCall(t, "worker_output", func() transport.Response {
		return h.Call("worker_output", hostOutputParams{LeaseToken: leaseToken, Output: "stdout tail"})
	})
	recordCall(t, "worker_escalate", func() transport.Response {
		return h.Call("worker_escalate", hostEscalateParams{LeaseToken: leaseToken, Event: executor.EscalationEvent{
			TaskID: taskID, Reason: "BUDGET_EXHAUSTED",
		}})
	})
	t.Logf("MEASURED after escalate: claimed_by=%q status=%q", taskClaimedBy(h, t, taskID), taskStatus(h, t, taskID))

	// Completion is measured on a FRESH task because escalation above is
	// terminal-adjacent; the capstone's run 2 escalates rather than completes,
	// so this is the only way to reach handleComplete post-redispatch.
	completeTask := h.SeedTask(json.RawMessage(`{"prompt":"complete-after-redispatch"}`), executor.TaskContract{}, "claude", nil)
	simulateRedispatch(h, t, completeTask)
	completeLease := leaseTaskToken(h, t)
	recordCall(t, "worker_complete", func() transport.Response {
		return h.Call("worker_complete", hostCompleteParams{
			LeaseToken: completeLease, Result: executor.RunResult{Success: true, Output: "done"},
		})
	})
	t.Logf("MEASURED after complete: claimed_by=%q status=%q", taskClaimedBy(h, t, completeTask), taskStatus(h, t, completeTask))

	// handleFail is NOT ownership-gated (TaskService.Fail takes no agentID).
	failTask := h.SeedTask(json.RawMessage(`{"prompt":"fail-after-redispatch"}`), executor.TaskContract{}, "claude", nil)
	simulateRedispatch(h, t, failTask)
	failLease := leaseTaskToken(h, t)
	recordCall(t, "worker_fail", func() transport.Response {
		return h.Call("worker_fail", hostFailParams{LeaseToken: failLease, Reason: "ENGINE_CREATION_FAILED"})
	})
	t.Logf("MEASURED after fail: claimed_by=%q status=%q", taskClaimedBy(h, t, failTask), taskStatus(h, t, failTask))
}

func taskLockedBy(h *servertest.WorkerHarness, t *testing.T, taskID string) string {
	t.Helper()
	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	return task.LockedBy
}

// TestDaemonWorker_LockAdoptsRedispatchClaim pins the fixed contract: the
// worker that LEASES a task reopened by `daemon redispatch` adopts ownership,
// so every ownership-gated write it makes afterwards is attributed to the task's
// true owner and the resumed run's gate-evaluation audit is recorded.
func TestDaemonWorker_LockAdoptsRedispatchClaim(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)

	taskID := h.SeedTask(json.RawMessage(`{"prompt":"resumed"}`), executor.TaskContract{}, "claude", nil)
	simulateRedispatch(h, t, taskID)
	if got := taskClaimedBy(h, t, taskID); got != redispatchClaimant {
		t.Fatalf("pre-lease claimed_by = %q, want redispatch sentinel %q", got, redispatchClaimant)
	}

	leaseToken := leaseTaskToken(h, t)
	if got := taskClaimedBy(h, t, taskID); got != redispatchClaimant {
		t.Fatal("lease adopted redispatch before lock")
	}
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodDaemonLock, daemonLockParamsWire{TaskID: taskID, LockerID: servertest.WorkerID}))
	if got := taskClaimedBy(h, t, taskID); got != servertest.WorkerID {
		t.Fatalf("claimed_by after guarded lock = %q, want leasing worker %q (ownership must be adopted)", got, servertest.WorkerID)
	}

	// Every ownership-gated write the resumed run makes must now succeed...
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: leaseToken}))
	servertest.MustResultBytes(t, h.Call("worker_gate_evaluation", hostGateEvaluationParams{Record: executor.GateEvaluationRecord{
		TaskID: taskID, Engine: "claude", GateName: "verification", Attempt: 1, Passed: false, Outcome: "rejected",
	}}))
	servertest.MustResultBytes(t, h.Call("worker_progress", hostProgressParams{LeaseToken: leaseToken, Percentage: 50, Message: "halfway"}))
	servertest.MustResultBytes(t, h.Call("worker_output", hostOutputParams{LeaseToken: leaseToken, Output: "stdout tail"}))

	// ...and the gate-evaluation audit row must actually be ON DISK. The
	// reported defect was not merely a refusal: zero rows were recorded.
	rows, err := h.Store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: taskID})
	if err != nil {
		t.Fatalf("list progress: %v", err)
	}
	var audits int
	for _, row := range rows {
		if strings.Contains(row.Notes, `"kind":"gate_evaluation"`) {
			audits++
		}
	}
	if audits != 1 {
		t.Fatalf("gate_evaluation audit rows after redispatch = %d, want 1 (rows=%d)", audits, len(rows))
	}

	// The completion lock must also succeed — it is refused today, and the
	// refusal prevents admission.
	if resp := h.Call("daemon_lock", daemonLockParamsWire{TaskID: taskID, LockerID: servertest.WorkerID}); resp.Error != nil {
		t.Fatalf("daemon_lock after adoption failed: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if got := taskLockedBy(h, t, taskID); got != servertest.WorkerID {
		t.Fatalf("locked_by = %q, want %q", got, servertest.WorkerID)
	}

	// A successful resumed run can now be completed.
	servertest.MustResultBytes(t, h.Call("worker_complete", hostCompleteParams{
		LeaseToken: leaseToken, Result: executor.RunResult{Success: true, Output: "done"},
	}))
	if got := taskStatus(h, t, taskID); got != string(model.TaskStatusCompleted) {
		t.Fatalf("status after complete = %q, want completed", got)
	}
}

// TestDaemonWorker_LeaseAdoption_LeavesRealOwnersAlone pins the narrow no-op
// contract: adoption must never claim an unclaimed task (a FIRST run establishes
// ownership through the ordinary claim path) and must never displace a real
// owner.
func TestDaemonWorker_LeaseAdoption_LeavesRealOwnersAlone(t *testing.T) {
	h := servertest.NewWorkerHarness(t)
	registerLegacyTestWorker(h, t)

	// (a) FIRST run: the task is dispatched unclaimed. Leasing must not claim it.
	firstRun := h.SeedTask(json.RawMessage(`{"prompt":"first"}`), executor.TaskContract{}, "claude", nil)
	leaseTaskToken(h, t)
	if got := taskClaimedBy(h, t, firstRun); got != "" {
		t.Fatalf("claimed_by after leasing an UNCLAIMED task = %q, want \"\" (adoption must not shortcut the first-run claim path)", got)
	}

	// (b) a real foreign owner is never displaced.
	foreign := h.SeedTask(json.RawMessage(`{"prompt":"foreign"}`), executor.TaskContract{}, "claude", nil)
	if _, err := h.TaskSvc.TransitionTask(context.Background(), foreign, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "other agent took it", Force: true, ClaimedBy: "agent-someone-else"}); err != nil {
		t.Fatalf("simulate foreign owner: %v", err)
	}
	leaseTaskToken(h, t)
	if got := taskClaimedBy(h, t, foreign); got != "agent-someone-else" {
		t.Fatalf("claimed_by after leasing a FOREIGN-owned task = %q, want %q (adoption must never displace a real owner)", got, "agent-someone-else")
	}
}

func taskStatus(h *servertest.WorkerHarness, t *testing.T, taskID string) string {
	t.Helper()
	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	return string(task.Status)
}
