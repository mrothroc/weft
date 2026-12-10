package pluginserver

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
)

func TestDeclineRequiresGrantAdmissionProof(t *testing.T) {
	for _, tc := range []struct {
		name, admission, wantAck, wantEffect string
		proven                               bool
	}{
		{"acknowledged", "ack", "acknowledged", "evidence_required", true},
		{"completed_lock_admission", "lock", "acknowledged", "evidence_required", true},
		{"workflow_without_proof", "", "unknown", "evidence_required", false},
		{"pre_ack", "", "unacknowledged", "pre_entry_verified", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			f.b.processDrainDeclared = false
			labels := map[string]string{worker.ProjectRootLabel: f.rootA, "external_effect_workspace_kind": "managed_worktree"}
			if tc.proven {
				labels["worker_admission_contract"] = "bound_lock_ack_v1"
			}
			f.must(t, host.MethodWorkerRegister, host.WorkerRegisterParams{Identity: worker.WorkerIdentity{
				WorkerID: "holder", Engines: []string{"fixture"}, Labels: labels,
			}})
			id := f.seed(t)
			payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{
				TaskSpec: json.RawMessage("{}"), RequiredEngine: "fixture",
				Workflow: &executor.WorkflowSpec{ProcessName: "fixture"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.DB().Exec("UPDATE task_queue SET task_spec=? WHERE task_id=?", payload, id); err != nil {
				t.Fatal(err)
			}
			fixed := f.b.snapshotBinding()
			raw, err := f.b.leasePrepared(t.Context(), fixed, host.RunContractVersion)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := coreproto.DecodeWorkerLease(raw)
			if err != nil || lease.Workflow == nil {
				t.Fatalf("workflow grant missing: %v", err)
			}
			binding := characterizationBinding(lease)
			ack := host.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken}
			lock := host.LockParams{WorkerExecutionBinding: binding, TaskID: id, LockerID: "holder"}
			switch tc.admission {
			case "ack":
				f.must(t, host.MethodWorkerAck, ack)
			case "lock":
				f.must(t, host.MethodDaemonLock, lock)
				redispatchRaceMustCall(t, f.b.handleExecutionUnlock, lock)
			}
			f.must(t, coreproto.MethodWorkerDecline, binding)
			var effect string
			if err := f.store.DB().QueryRow("SELECT external_effect_recovery_state FROM task_queue WHERE id=?", lease.LeaseToken).Scan(&effect); err != nil {
				t.Fatal(err)
			}
			if effect != tc.wantEffect {
				t.Fatalf("decline effect state = %q, want %q", effect, tc.wantEffect)
			}
			var gotAck string
			if err := f.store.DB().QueryRow("SELECT grant_acknowledgement_state FROM task_queue WHERE id=?", lease.LeaseToken).Scan(&gotAck); err != nil {
				t.Fatalf("grant acknowledgement unavailable: %v", err)
			}
			if gotAck != tc.wantAck {
				t.Fatalf("grant acknowledgement = %q, want %q", gotAck, tc.wantAck)
			}
			if tc.admission == "" {
				if _, err := f.call(t, host.MethodWorkerAck, ack); err == nil {
					t.Fatal("expired generation acknowledged after decline")
				}
				if _, err := f.call(t, host.MethodDaemonLock, lock); err == nil {
					t.Fatal("expired generation admitted a lock after decline")
				}
			}
			replacement, err := f.b.leasePrepared(t.Context(), fixed, host.RunContractVersion)
			if tc.wantEffect == "evidence_required" {
				bindingCharacterizationError(t, err, host.CodeNoTasks)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			next, err := coreproto.DecodeWorkerLease(replacement)
			if err != nil || next.TaskID != lease.TaskID || next.LeaseGeneration == lease.LeaseGeneration || next.Run.Attempt != lease.Run.Attempt+1 {
				t.Fatalf("pre-Ack decline did not admit one fresh grant: %v", err)
			}
		})
	}
}
