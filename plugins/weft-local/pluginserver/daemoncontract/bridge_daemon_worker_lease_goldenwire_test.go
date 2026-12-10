package daemoncontract_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
	public "wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

const goldenWorkerLeaseJSON = `{"run_contract_version":1,"run_binding":{"run_id":"run-golden","attempt":1,"dispatched_at":"2026-10-01T00:00:00Z","placement":"pool","lease":{"lease_token":"task-golden","lease_generation":"1"}},"lease_generation":"1","lease_token":"task-golden","task_id":"task-golden","task_spec":{"prompt":"golden lease","task":{"id":"task-golden","title":"Golden lease task"},"metadata":{"priority":"high","labels":["wire","pin"]}},"contract":{"execution_timeout":900000000000,"revision_budget":4,"gate_names":["design_review","code_review","acceptance"],"workspace_mode":"worktree","model":"gpt-5.2"},"lease_timeout":300000000000,"required_engine":"codex","workflow":{"process_name":"software-engineering","start_state":"needs_design","target_state":"completed"},"process_drain_version":1,"process_host":{"scope_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","boot_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}`

func TestDaemonWorker_LeaseGoldenWire(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)

	taskSpec := json.RawMessage(`{"prompt":"golden lease","task":{"id":"task-golden","title":"Golden lease task"},"metadata":{"priority":"high","labels":["wire","pin"]}}`)
	contract := executor.TaskContract{
		ExecutionTimeout: 15 * time.Minute,
		RevisionBudget:   4,
		GateNames:        []string{"design_review", "code_review", "acceptance"},
		WorkspaceMode:    "worktree",
		Model:            "gpt-5.2",
	}
	workflow := &executor.WorkflowSpec{
		ProcessName: "software-engineering",
		StartState:  "needs_design",
		TargetState: "completed",
	}

	rawPayload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{
		TaskSpec:       taskSpec,
		RequiredEngine: "codex",
		Contract:       contract,
		Workflow:       workflow,
	})
	if err := h.Leaser.Enqueue(context.Background(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     "task-golden",
		RawPayload: rawPayload,
		Priority:   7,
	}); err != nil {
		t.Fatalf("enqueue golden task: %v", err)
	}

	native := processRecoveryFixtureHost(t)
	got := servertest.MustResultBytes(t, h.Call("worker_lease", public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: native, RunContractVersion: daemonproto.RunContractVersion}))
	if goldenWorkerLeaseJSON == "" {
		t.Fatalf("captured worker_lease golden JSON:\n%s", string(got))
	}
	if err := checkGoldenLeaseHost(got, native); err != nil {
		t.Fatal(err)
	}
	issued, err := public.DecodeWorkerLeaseForRecovery(got)
	if err != nil {
		t.Fatal(err)
	}
	if issued.Run.Validate() != nil || issued.Run.Attempt != 1 || issued.Run.Lease.Token != issued.LeaseToken || issued.Run.Lease.Generation != issued.LeaseGeneration {
		t.Fatal("invalid real stdio run binding")
	}
	if issued.ExecutionID == "" {
		t.Fatal("lease did not issue execution identity")
	}
	var row string
	if err := h.Store.DB().QueryRow(`SELECT id FROM task_queue WHERE task_id=?`, issued.TaskID).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if issued.LeaseToken != row || issued.LeaseGeneration != "1" {
		t.Fatal("row/generation wire identity mismatch")
	}
	var pinned public.WorkerLeaseResult
	if err := json.Unmarshal([]byte(goldenWorkerLeaseJSON), &pinned); err != nil {
		t.Fatal(err)
	}
	issued.ProcessHost = pinned.ProcessHost
	issued.Run.RunID = "run-golden"
	issued.Run.Lease.Token = "task-golden"
	issued.LeaseToken = "task-golden" // Normalize nondeterministic row UUID after asserting it.
	issued.ExecutionID = ""
	got, err = json.Marshal(issued)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != goldenWorkerLeaseJSON {
		t.Fatalf("worker_lease JSON drifted:\ngot:  %s\nwant: %s", string(got), goldenWorkerLeaseJSON)
	}
}

func checkGoldenLeaseHost(raw []byte, want public.ProcessHostIdentity) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	host, err := public.DecodeProcessHostIdentity(fields["process_host"])
	if err != nil {
		return fmt.Errorf("worker_lease process_host missing or malformed: %w", err)
	}
	if host != want {
		return fmt.Errorf("worker_lease process_host differs from native request")
	}
	return nil
}
func TestWorkerLeaseGoldenHostEncoding(t *testing.T) {
	t.Parallel()
	var pinned public.WorkerLeaseResult
	if err := json.Unmarshal([]byte(goldenWorkerLeaseJSON), &pinned); err != nil {
		t.Fatal(err)
	}
	pinned.ExecutionID = "golden-encoding"
	raw, err := json.Marshal(pinned)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := public.DecodeWorkerLeaseForRecovery(raw); err != nil {
		t.Fatal("worker_lease wire shape", err)
	}
	if err = checkGoldenLeaseHost(raw, pinned.ProcessHost); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{}`, `{"host":` + string(mustGoldenHost(t, pinned.ProcessHost)) + `}`, `{"nested":{"process_host":` + string(mustGoldenHost(t, pinned.ProcessHost)) + `}}`, `{"process_host":null}`, `{"process_host":{"scope_id":"wrong","boot_id":"wrong"}}`} {
		if err = checkGoldenLeaseHost([]byte(raw), pinned.ProcessHost); err == nil {
			t.Fatal("accepted missing, renamed, misplaced or invalid process_host", raw)
		}
	}
	foreign := pinned.ProcessHost
	foreign.ScopeID = foreign.BootID
	raw, err = json.Marshal(public.WorkerLeaseResult{ProcessDrainVersion: 1, ProcessHost: foreign})
	if err != nil {
		t.Fatal(err)
	}
	if err = checkGoldenLeaseHost(raw, pinned.ProcessHost); err == nil {
		t.Fatal("accepted foreign process_host")
	}
}
func mustGoldenHost(t *testing.T, host public.ProcessHostIdentity) []byte {
	t.Helper()
	raw, err := json.Marshal(host)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
