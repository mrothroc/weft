package daemoncontract_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// The host* names below are aliases of the SHARED wire declarations in
// internal/daemon/daemonproto — the same structs the host client
// (internal/cli/daemon_worker_plugin_backend.go) and the plugin handlers both
// compile against. The contract tests in this package assert these shapes
// against LITERAL JSON key sets; do not edit those literals to make a test
// pass — a drift there is a cross-process protocol change, and the host
// client and plugin handlers must move together.
type hostPluginWorkerLease = public.WorkerLeaseResult

type (
	hostLeaseTokenParams     = daemonproto.LeaseTokenParams
	hostProgressParams       = daemonproto.WorkerProgressParams
	hostOutputParams         = daemonproto.WorkerOutputParams
	hostCompleteParams       = public.WorkerCompleteParams
	hostFailParams           = public.WorkerFailParams
	hostEscalateParams       = public.WorkerEscalateParams
	hostGateEvaluationParams = daemonproto.WorkerGateEvaluationParams
	hostRegisterParams       = daemonproto.WorkerRegisterParams
)

const maxWorkerOutputNoteBytes = 64 * 1024

// TestDaemonWorker_E2E_EnqueueLeaseAckProgressComplete drives the full round
// trip against the plugin SQLite store and asserts the lease is FULLY HYDRATED.
func TestDaemonWorker_E2E_EnqueueLeaseAckProgressComplete(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	spec := json.RawMessage(`{"prompt":"do the thing","task":{"id":"x"}}`)
	contract := executor.TaskContract{
		ExecutionTimeout: 30 * time.Minute,
		RevisionBudget:   2,
		GateNames:        []string{"plan_structure"},
		WorkspaceMode:    "worktree",
	}
	wf := &executor.WorkflowSpec{ProcessName: "software-engineering", StartState: "todo", TargetState: "completed"}
	taskID := h.SeedTask(spec, contract, "claude", wf)

	// register
	regResp := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{
		WorkerID: servertest.WorkerID, Engines: []string{"claude", "codex", "engine"}, MaxParallel: 1, Version: "1.0",
	}})
	var reg coreworker.RegisterResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, regResp), &reg); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	if !reg.Accepted || reg.WorkerID != servertest.WorkerID {
		t.Fatalf("register = %+v, want accepted worker %q", reg, servertest.WorkerID)
	}

	// heartbeat
	hbResp := h.Call("worker_heartbeat", nil)
	var hb coreworker.HeartbeatResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, hbResp), &hb); err != nil {
		t.Fatalf("decode heartbeat: %v", err)
	}
	if !hb.OK {
		t.Fatal("heartbeat OK = false")
	}

	// lease — decode through the HOST struct to assert wire-shape compatibility.
	leaseResp := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease into host struct: %v", err)
	}
	if lease.LeaseToken == taskID || lease.TaskID != taskID {
		t.Fatalf("lease token/id = %q/%q, want %q (distinct row token)", lease.LeaseToken, lease.TaskID, taskID)
	}
	// FULLY HYDRATED assertions.
	if string(lease.TaskSpec) == "" || string(lease.TaskSpec) == "null" {
		t.Fatal("lease task_spec is empty — not hydrated")
	}
	var gotSpec, wantSpec map[string]any
	_ = json.Unmarshal(lease.TaskSpec, &gotSpec)
	_ = json.Unmarshal(spec, &wantSpec)
	if gotSpec["prompt"] != wantSpec["prompt"] {
		t.Fatalf("lease task_spec prompt = %v, want %v", gotSpec["prompt"], wantSpec["prompt"])
	}
	if lease.Contract.RevisionBudget != contract.RevisionBudget || lease.Contract.WorkspaceMode != contract.WorkspaceMode {
		t.Fatalf("lease contract = %+v, want %+v", lease.Contract, contract)
	}
	if lease.LeaseTimeout <= 0 {
		t.Fatalf("lease_timeout = %v, want > 0", lease.LeaseTimeout)
	}
	if lease.RequiredEngine != "claude" {
		t.Fatalf("required_engine = %q, want claude", lease.RequiredEngine)
	}
	if lease.Workflow == nil || lease.Workflow.ProcessName != "software-engineering" {
		t.Fatalf("workflow = %+v, want software-engineering", lease.Workflow)
	}

	// ack
	if got := servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken})); len(got) != 0 && string(got) != "null" {
		t.Fatalf("ack result = %s, want null", got)
	}

	// progress
	servertest.MustResultBytes(t, h.Call("worker_progress", hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 50, Message: "halfway"}))

	// output
	servertest.MustResultBytes(t, h.Call("worker_output", hostOutputParams{LeaseToken: lease.LeaseToken, Output: "stdout tail"}))

	// gate evaluation (no-op success)
	servertest.MustResultBytes(t, h.Call("worker_gate_evaluation", hostGateEvaluationParams{Record: executor.GateEvaluationRecord{
		TaskID: taskID, Engine: "claude", GateName: "plan_structure", Attempt: 1, Passed: true,
	}}))

	// complete
	servertest.MustResultBytes(t, h.Call("worker_complete", hostCompleteParams{
		LeaseToken: lease.LeaseToken,
		Result:     executor.RunResult{Success: true, Output: "done"},
	}))

	// Verify task reached terminal state in the plugin store.
	final, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get final task: %v", err)
	}
	if final.Status != model.TaskStatusCompleted {
		t.Fatalf("final task status = %q, want completed", final.Status)
	}
}

// TestDaemonWorker_Complete_Idempotent asserts a re-delivered worker_complete
// succeeds rather than erroring.
func TestDaemonWorker_Complete_Idempotent(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)

	leaseResp := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
	servertest.MustResultBytes(t, h.Call("worker_progress", hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 10, Message: "go"}))
	servertest.MustResultBytes(t, h.Call("worker_complete", hostCompleteParams{LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}}))

	// Second delivery must NOT error.
	resp := h.Call("worker_complete", hostCompleteParams{LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}})
	if resp.Error != nil {
		t.Fatalf("idempotent re-complete returned error: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	final, _ := h.TaskSvc.Get(context.Background(), taskID)
	if final.Status != model.TaskStatusCompleted {
		t.Fatalf("final status = %q, want completed", final.Status)
	}
}

// TestDaemonWorker_Fail_Idempotent asserts a re-delivered worker_fail succeeds.
func TestDaemonWorker_Fail_Idempotent(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	_ = h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)

	leaseResp := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
	servertest.MustResultBytes(t, h.Call("worker_fail", hostFailParams{LeaseToken: lease.LeaseToken, Reason: "boom"}))

	resp := h.Call("worker_fail", hostFailParams{LeaseToken: lease.LeaseToken, Reason: "boom"})
	if resp.Error != nil {
		t.Fatalf("idempotent re-fail returned error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
}

// TestDaemonWorker_Ack_Idempotent asserts a re-delivered worker_ack by the same
// worker is a no-op success (matches the storeTaskLocker double-claim case).
func TestDaemonWorker_Ack_Idempotent(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	_ = h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)

	leaseResp := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
	resp := h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken})
	if resp.Error != nil {
		t.Fatalf("idempotent re-ack returned error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
}

// TestDaemonWorker_Output_AfterComplete_Refused asserts a late worker_output
// flush cannot create new progress using a terminal receipt.
func TestDaemonWorker_Output_AfterComplete_Refused(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	_ = h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)

	leaseResp := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
	servertest.MustResultBytes(t, h.Call("worker_progress", hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 10, Message: "go"}))
	servertest.MustResultBytes(t, h.Call("worker_complete", hostCompleteParams{LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}}))

	// A terminal receipt cannot authorize a new output write.
	resp := h.Call("worker_output", hostOutputParams{LeaseToken: lease.LeaseToken, Output: "trailing stdout"})
	if resp.Error == nil || resp.Error.Code != public.CodeLeaseLost {
		t.Fatalf("late output admitted a terminal receipt: %+v", resp.Error)
	}
}

func TestDaemonWorker_Output_OversizedPayloadCapped(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID, lease := h.LeaseAndAckTask(t)

	prefix := strings.Repeat("x", 300*1024-maxWorkerOutputNoteBytes-1)
	suffix := strings.Repeat("tail-block-", (maxWorkerOutputNoteBytes-1)/len("tail-block-")+1)
	suffix = suffix[:maxWorkerOutputNoteBytes-1]
	payload := prefix + "é" + suffix
	cut := len(payload) - maxWorkerOutputNoteBytes
	if utf8.RuneStart(payload[cut]) {
		t.Fatalf("test payload cutpoint is a rune start; fixture no longer exercises boundary adjustment")
	}

	servertest.MustResultBytes(t, h.Call("worker_output", hostOutputParams{LeaseToken: lease.LeaseToken, Output: payload}))

	note := h.LatestProgressNote(t, taskID)
	if len(note) > maxWorkerOutputNoteBytes+100 {
		t.Fatalf("progress note length = %d, want <= %d", len(note), maxWorkerOutputNoteBytes+100)
	}
	if !strings.HasSuffix(note, payload[len(payload)-1024:]) {
		t.Fatal("progress note does not retain the final output tail")
	}
	if !strings.Contains(note, "truncated, showing last") {
		t.Fatalf("progress note missing truncation marker: %q", note[:min(len(note), 120)])
	}
	if !strings.Contains(note, strconv.Itoa(len(payload))) {
		t.Fatalf("progress note missing original byte count %d", len(payload))
	}
	if !utf8.ValidString(note) {
		t.Fatal("progress note contains invalid UTF-8")
	}
}

func TestDaemonWorker_Output_SmallPayloadUntouched(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID, lease := h.LeaseAndAckTask(t)

	payload := "small stdout tail"
	servertest.MustResultBytes(t, h.Call("worker_output", hostOutputParams{LeaseToken: lease.LeaseToken, Output: payload}))

	note := h.LatestProgressNote(t, taskID)
	if want := "executor output: " + payload; note != want {
		t.Fatalf("progress note = %q, want %q", note, want)
	}
}

// TestDaemonWorker_Lease_NoTasks asserts an empty queue yields the NO_TASKS
// protocol error (the host maps this to executor.ErrNoTasks).
func TestDaemonWorker_Lease_NoTasks(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	resp := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if resp.Error == nil {
		t.Fatal("expected NO_TASKS protocol error on empty queue, got nil")
	}
	if resp.Error.Code != "NO_TASKS" {
		t.Fatalf("error code = %q, want NO_TASKS", resp.Error.Code)
	}
}

// TestDaemonWorker_LeaseExpiry_Reclaim asserts an expired lease becomes
// re-leasable (clean requeue if the plugin restarts mid-task).
func TestDaemonWorker_LeaseExpiry_Reclaim(t *testing.T) {
	// Non-managed re-grant: an expired tmpdir grant is held under its recorded
	// allocation instead, so the non-managed arm is project_root.
	for _, kind := range []string{public.ExternalEffectWorkspaceManaged, public.ExternalEffectWorkspaceProject} {
		t.Run(kind, func(t *testing.T) { testWorkerLeaseExpiryReclaim(t, kind) })
	}
}

func testWorkerLeaseExpiryReclaim(t *testing.T, kind string) {
	// AC 9 legacy control: this original regrant case uses a pre-capability
	// grant policy (stored by the provider), not an unknown declared hold.

	h := servertest.NewWorkerHarness(t)
	registerLegacyTestWorker(h, t, kind)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)

	// First lease claims the queue row.
	first := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var firstLease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, first), &firstLease); err != nil {
		t.Fatalf("decode first lease: %v", err)
	}
	if firstLease.TaskID != taskID {
		t.Fatalf("first lease task = %q, want %q", firstLease.TaskID, taskID)
	}

	// While leased, a second lease finds nothing.
	second := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if second.Error == nil || second.Error.Code != "NO_TASKS" {
		t.Fatalf("second lease while held = %+v, want NO_TASKS", second.Error)
	}

	// Force the lease to expire in the DB.
	if _, err := h.Store.DB().Exec(
		`UPDATE task_queue SET lease_expires_at = datetime('now', '-1 hour') WHERE task_id = ?`,
		taskID,
	); err != nil {
		t.Fatalf("expire lease: %v", err)
	}

	// A fresh lease must reclaim the expired row.
	third := h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if kind == public.ExternalEffectWorkspaceManaged {
		if third.Error == nil || third.Error.Code != daemonproto.CodeNoTasks {
			t.Fatal("managed expiry admitted a replacement")
		}
		assertManagedWithoutLocatorHeld(t, h.Store.DB(), firstLease.LeaseToken)
		return
	}
	var thirdLease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, third), &thirdLease); err != nil {
		t.Fatalf("decode reclaimed lease: %v", err)
	}
	if thirdLease.TaskID != taskID {
		t.Fatalf("reclaimed lease task = %q, want %q", thirdLease.TaskID, taskID)
	}
}
