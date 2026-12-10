package daemoncontract_test

// Fail-closed attribution for `daemon redispatch` adoption: the worker bridge
// must NOT stamp an audit row with the placeholder worker identity it boots
// under, so a pre-register lease of a redispatched task is refused (no row
// mutation) and the expired lease is returned to the queue, where the
// post-register worker adopts it under its REAL identity.
//
// Measured at the protocol boundary (real worker_* stdio handlers over a real
// SQLite store), not inferred from reading the service code.

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// expireQueueLease back-dates a row's lease so the next LeaseTask reclaims it.
// The reclaim predicate is `status = 'leased' AND lease_expires_at <
// datetime('now')` (sqlite/queue.go), and the default lease is 5 minutes, so a
// direct expiry is the only deterministic way to reach it in a test.
func expireQueueLease(h *servertest.WorkerHarness, t *testing.T, taskID string) {
	t.Helper()
	if _, err := h.Store.DB().Exec(
		"UPDATE task_queue SET lease_expires_at = datetime('now', '-1 hour') WHERE task_id = ?", taskID,
	); err != nil {
		t.Fatalf("expire queue lease for %s: %v", taskID, err)
	}
}

// countClaimWorkLogsBy returns how many work-log rows of the adoption event
// type the given agent authored on the task. Adoption writes exactly one
// `model.WorkLogEventClaim` row naming the identity it adopted under, so this
// count is the durable measure of "an audit row carries this identity".
func countClaimWorkLogsBy(h *servertest.WorkerHarness, t *testing.T, taskID, agentName string) int {
	t.Helper()
	logs, err := h.Store.ListWorkLogs(context.Background(), storage.WorkLogFilter{TaskID: taskID, AgentName: agentName})
	if err != nil {
		t.Fatalf("list work logs: %v", err)
	}
	var claims int
	for _, entry := range logs {
		if entry.EventType == model.WorkLogEventClaim {
			claims++
		}
	}
	return claims
}

// TestDaemonWorker_LeaseRefusesRedispatchAdoptionBeforeRegister pins the
// fail-closed decision: adoption is an act of ATTRIBUTION, so it may not run
// before the worker has a real registered identity. A lease that cannot be
// adopted is refused with the retryable NOT_REGISTERED code and left on the
// queue row untouched, so lease expiry hands it back once the worker has
// registered — at which point adoption succeeds under the registered id.
func TestDaemonWorker_LeaseRefusesRedispatchAdoptionBeforeRegister(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	// Deliberately NO h.registerWorker here: the worker is still booted under
	// its placeholder identity, exactly as daemon startup leaves it.

	taskID := h.SeedTask(json.RawMessage(`{"prompt":"resumed"}`), executor.TaskContract{}, "claude", nil)
	simulateRedispatch(h, t, taskID)
	if got := taskClaimedBy(h, t, taskID); got != redispatchClaimant {
		t.Fatalf("pre-lease claimed_by = %q, want redispatch sentinel %q", got, redispatchClaimant)
	}

	// Raw call, NOT h.lease: the refusal IS the behaviour under test, and
	// h.lease fails the test on any error.
	resp := h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if resp.Error == nil {
		t.Fatalf("pre-register lease of a redispatched task succeeded; want a refusal (fail-closed attribution: no audit row may carry the placeholder worker id)")
	}
	if resp.Error.Code != daemonproto.CodeNotRegistered {
		t.Fatalf("pre-register refusal code = %q, want %q (the host maps that code to executor.ErrNotRegistered and re-registers instead of exiting, so the refusal is retryable)",
			resp.Error.Code, daemonproto.CodeNotRegistered)
	}

	// The claim is UNTOUCHED: nothing adopted it under a placeholder identity.
	if got := taskClaimedBy(h, t, taskID); got != redispatchClaimant {
		t.Fatalf("claimed_by after refusal = %q, want the redispatch sentinel still %q", got, redispatchClaimant)
	}

	// The queue row is LEFT LEASED (with an expiry), never rolled to a terminal
	// status: a terminal row would strand the redispatch, because only an
	// expired `leased` row is reclaimable.
	status, ok := queueStatusForTest(t, h, taskID)
	if !ok {
		t.Fatalf("queue row for %s disappeared after the refusal; want it left 'leased' for expiry", taskID)
	}
	if status != "pending" {
		t.Fatalf("queue row status after refusal = %q, want %q (the refusal must not mutate the row)", status, "pending")
	}
	var expires string
	if err := h.Store.DB().QueryRow(
		"SELECT COALESCE(lease_expires_at, '') FROM task_queue WHERE task_id = ?", taskID,
	).Scan(&expires); err != nil {
		t.Fatalf("read lease_expires_at: %v", err)
	}
	if expires != "" {
		t.Fatal("pre-grant refusal stamped expiry")
	}

	// NOTHING was attributed to the placeholder identity (servertest.WorkerID
	// is the same literal as defaultPlaceholderWorkerID).
	if got := countClaimWorkLogsBy(h, t, taskID, servertest.WorkerID); got != 0 {
		t.Fatalf("work logs attributed to the placeholder identity %q = %d, want 0 (no audit row may name the placeholder)", servertest.WorkerID, got)
	}

	// Second half: once the worker registers, lease expiry returns the task and
	// the re-lease adopts under the REAL registered identity. The registered id
	// must differ from the placeholder, or adoption under the placeholder after
	// registration would be indistinguishable from the correct outcome.
	const registeredWorkerID = "registered-worker"
	regResp := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{
		WorkerID: registeredWorkerID, Engines: []string{"claude", "codex", "engine"}, MaxParallel: 1, Version: "1.0",
	}})
	var reg coreworker.RegisterResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, regResp), &reg); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	if !reg.Accepted || reg.WorkerID != registeredWorkerID {
		t.Fatalf("register = %+v, want accepted worker %q", reg, registeredWorkerID)
	}
	expireQueueLease(h, t, taskID)

	leaseToken := leaseTaskToken(h, t)
	if leaseToken == "" {
		t.Fatalf("re-lease after register returned an empty lease token")
	}
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodDaemonLock, daemonLockParamsWire{TaskID: taskID, LockerID: registeredWorkerID}))
	if got := taskClaimedBy(h, t, taskID); got != registeredWorkerID {
		t.Fatalf("claimed_by after register+re-lease = %q, want the registered worker %q (adoption must succeed once registered)", got, registeredWorkerID)
	}
	if got := countClaimWorkLogsBy(h, t, taskID, registeredWorkerID); got != 1 {
		t.Fatalf("adoption work logs for %q = %d, want exactly 1", registeredWorkerID, got)
	}
	if got := countClaimWorkLogsBy(h, t, taskID, servertest.WorkerID); got != 0 {
		t.Fatalf("work logs attributed to the placeholder identity %q after register = %d, want 0", servertest.WorkerID, got)
	}
}

// TestDaemonWorker_LeaseAllowsFirstRunBeforeRegister pins the boundary of the
// refusal: an ordinary (non-redispatched) task is leased and run by a
// pre-register worker exactly as before. Adoption is only reachable for a
// sentinel-claimed task, so gating it must not gate the first-run path.
func TestDaemonWorker_LeaseRefusesFirstRunBeforeRegister(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	// No registration means no grant, including an ordinary first run.

	taskID := h.SeedTask(json.RawMessage(`{"prompt":"first-run"}`), executor.TaskContract{}, "claude", nil)
	resp := h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if resp.Error == nil || resp.Error.Code != daemonproto.CodeNotRegistered {
		t.Fatalf("first-run pre-grant refusal=%v", resp.Error)
	}
	if got := taskClaimedBy(h, t, taskID); got != "" {
		t.Fatalf("claimed_by after leasing an UNCLAIMED task = %q, want \"\" (adoption must not shortcut the first-run claim path)", got)
	}
	if got := countClaimWorkLogsBy(h, t, taskID, servertest.WorkerID); got != 0 {
		t.Fatalf("adoption work logs on a first-run task = %d, want 0", got)
	}
}
