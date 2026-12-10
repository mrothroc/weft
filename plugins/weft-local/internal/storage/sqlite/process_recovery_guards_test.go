package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestProcessRecoverySharedProofCASRefusesStaleHeldRevision(t *testing.T) {
	s, h, record := recoveryTestFixture(t)
	begin := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
	if _, err := recoveryTestApply(t, s, begin); err != nil {
		t.Fatal(err)
	}
	proof, _ := json.Marshal(public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}})
	err := s.WithTx(t.Context(), func(tx storage.Store) error {
		return compareAndSwapProcessHoldProof(context.Background(), tx.(*txStore), h.ID, 1, proof)
	})
	if !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("shared proof CAS accepted a stale held revision", err)
	}
	saved, err := s.GetProcessHold(t.Context(), h.ID)
	if err != nil || saved.Revision != 2 || saved.CapacityState != "held" {
		t.Fatal("stale proof CAS changed hold", err)
	}
}
func TestProcessRecoveryOperationIDCannotReleaseAnotherHeldAcquisition(t *testing.T) {
	s, h, record := recoveryTestFixture(t)
	begin := public.WorkerProcessRecoveryApplyParams{Version: 1, Action: "begin_census", HoldID: h.ID, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), RecoveryDigest: record.Digest, Host: record.Host}
	if _, err := recoveryTestApply(t, s, begin); err != nil {
		t.Fatal(err)
	}
	other := h
	other.ID, other.QueueID, other.TaskID, other.RunID = "other-hold", "other-queue", "other-task", "other-run"
	if _, err := s.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root,process_drain_hold_required) SELECT 'other-queue','other-task',task_spec,status,leased_by,lease_generation,'other-run',run_attempt,placement,project_root,process_drain_hold_required FROM task_queue WHERE id=?`, h.QueueID); err != nil {
		t.Fatal(err)
	}
	preserveProcessHold(t, s, processHoldContext(other), other)
	intent := releaseIntent(other.ID)
	intent.OperationID = begin.OperationID
	if _, err := releaseProcessTest(t, s, intent, "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("recovery UUID released a different held acquisition", err)
	}
}
