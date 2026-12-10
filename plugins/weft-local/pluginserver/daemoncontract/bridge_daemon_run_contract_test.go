package daemoncontract_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestRunContractRealStdioAdmissionRoundtrip(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	raw := servertest.MustResultBytes(t, h.Call(hostproto.MethodRunContract, nil))
	contract, err := hostproto.DecodeRunContractResult(raw)
	if err != nil || contract.PoolAdmissionDedup != hostproto.PoolAdmissionDedupContract || contract.DedupNamespaceID == "" {
		t.Fatalf("missing durable dedup contract: %s %v", raw, err)
	}

	req := mcp.EnqueueRequest{AdmissionKey: "producer-key", Run: poolidentity.Admission(), TaskID: "opaque-task", TaskSpec: []byte(`{"prompt":"payload"}`), RequiredEngine: "codex", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}}
	p, _ := prepareGuardedStdioAdmission(t, h.daemonStdioSession, req)
	for range 2 {
		raw = servertest.MustResultBytes(t, h.Call(hostproto.MethodEnqueue, p))
		if _, err = hostproto.DecodeGuardedEnqueueResult(raw, p); err != nil {
			t.Fatal(err)
		}
	}
	var rows int
	if err = h.store.DB().QueryRow(`SELECT count(*) FROM task_queue`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("stdio replay created %d rows", rows)
	}
	for _, version := range []int{0, 2} {
		p.RunContractVersion = version
		if response := h.Call(hostproto.MethodEnqueue, p); response.Error == nil {
			t.Fatalf("accepted old enqueue version %d", version)
		}
	}
	if err = h.store.DB().QueryRow(`SELECT count(*) FROM task_queue`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("refusal wrote queue: rows=%d error=%v", rows, err)
	}
}
func TestRunContractOldWorkerRequestRefusesBeforeGrant(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	h.SeedTask(json.RawMessage(`{"prompt":"pending"}`), executor.TaskContract{}, "codex", nil)
	for _, p := range []any{nil, daemonproto.WorkerLeaseParams{}, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 3}} {
		response := h.Call(daemonproto.MethodWorkerLease, p)
		if response.Error == nil || response.Error.Code != daemonproto.CodeInvalidParams {
			t.Fatalf("old worker admitted: %+v", response)
		}
	}
	var generation string
	var attempt int
	if err := h.Store.DB().QueryRow(`SELECT lease_generation,run_attempt FROM task_queue`).Scan(&generation, &attempt); err != nil || generation != "0" || attempt != 0 {
		t.Fatalf("old worker allocated grant: generation=%s attempt=%d error=%v", generation, attempt, err)
	}

}

func TestRunContractBoundWriteRefusesAlteredRunFacts(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	h.SeedTask(json.RawMessage(`{"prompt":"bound write"}`), executor.TaskContract{}, "codex", nil)
	var lease daemonproto.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1})), &lease); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*executor.RunBinding){func(r *executor.RunBinding) { r.RunID = "other" }, func(r *executor.RunBinding) { r.Attempt++ }, func(r *executor.RunBinding) { r.Placement = "other" }, func(r *executor.RunBinding) { r.PredecessorRunID = "other" }, func(r *executor.RunBinding) { r.Lease.Generation = "other" }} {
		run := lease.Run
		mutate(&run)
		ref := lease.Run.Lease
		p := hostproto.WorkerProgressParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref, Run: &run}, LeaseToken: lease.LeaseToken, Percentage: 50, Message: "forged identity"}
		response := h.Call(hostproto.MethodWorkerProgress, p)
		if response.Error == nil {
			t.Fatalf("altered run facts accepted: %+v", run)
		}
	}
}
