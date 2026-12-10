package daemoncontract_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestCompletionLockRefusalRollsBackRedispatchAdoption(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	simulateRedispatch(h, t, taskID)
	registerTestWorker(h, t)
	token := leaseTaskToken(h, t)
	if taskClaimedBy(h, t, taskID) != redispatchClaimant {
		t.Fatal("queue grant adopted claim before transactional lock")
	}
	if _, err := h.Store.DB().Exec(`CREATE TRIGGER refuse_completion_lock BEFORE UPDATE OF locked_by ON tasks WHEN NEW.locked_by != '' BEGIN SELECT RAISE(ABORT,'lock refused'); END`); err != nil {
		t.Fatal(err)
	}
	beforeTask, err := h.Store.GetTask(t.Context(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	binding := h.Bindings[token]
	response := h.Call(daemonproto.MethodDaemonLock, struct {
		coreproto.WorkerExecutionBinding
		TaskID   string `json:"task_id"`
		LockerID string `json:"locker_id"`
	}{binding, taskID, servertest.WorkerID})
	if response.Error == nil {
		t.Fatal("transactional completion lock unexpectedly accepted")
	}
	if taskClaimedBy(h, t, taskID) != redispatchClaimant {
		t.Fatal("lock refusal changed redispatch owner")
	}
	afterTask, err := h.Store.GetTask(t.Context(), taskID)
	if err != nil || !reflect.DeepEqual(beforeTask, afterTask) {
		t.Fatal("lock refusal changed task state")
	}
}

func TestCompletionLockAuditRefusalRollsBackClaim(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	if _, err := h.Store.DB().Exec(`CREATE TRIGGER refuse_lock_claim_audit BEFORE INSERT ON work_logs BEGIN SELECT RAISE(ABORT,'claim audit refused'); END`); err != nil {
		t.Fatal(err)
	}
	registerTestWorker(h, t)
	leaseTaskToken(h, t)
	response := h.Call(daemonproto.MethodDaemonLock, daemonLockParamsWire{TaskID: taskID, LockerID: servertest.WorkerID})
	if response.Error == nil {
		t.Fatal("completion lock accepted a missing claim audit")
	}
	if taskClaimedBy(h, t, taskID) != "" || taskLockedBy(h, t, taskID) != "" {
		t.Fatal("claim audit refusal left task or lock effects")
	}
}
