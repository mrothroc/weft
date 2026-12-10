package pluginserver

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestBridgeRowTokenNeverAddressesTaskIdentity(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	if err := b.bindOwner(b.ownerID(), root, []string{"codex", "engine"}); err != nil {
		t.Fatal(err)
	}
	if err := b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "actual-task", ProjectRoot: root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var lease coreproto.WorkerLeaseResult
	if err = json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	var generation string
	if err = store.DB().QueryRow(`SELECT lease_generation FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: generation}
	p := daemonproto.WorkerGateEvaluationParams{WorkerExecutionBinding: coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref}, Record: executor.GateEvaluationRecord{TaskID: lease.LeaseToken, GateName: "guard"}}
	// This is a real issued binding, with the row token deliberately supplied in
	// the task-ID slot. A task lookup must not happen under that mistaken identity.
	raw, _ = json.Marshal(p)
	if _, err = b.handleGateEvaluation(t.Context(), raw); err == nil {
		t.Fatal("bridge accepted lease token in task-ID slot")
	}
	p.Record.TaskID = lease.TaskID
	ctx, err := b.executionContext(t.Context(), p.WorkerExecutionBinding, p.Record.TaskID)
	if err != nil {
		t.Fatal("correct resolved task identity refused: ", err)
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	if binding.TaskID != lease.TaskID || binding.Lease != ref {
		t.Fatal("resolved task binding lost")
	}
}
