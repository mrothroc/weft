package daemoncontract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestBridgeTokenTaskIDAdversarialGuard(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID, lease := h.LeaseAndAckTask(t)
	// The decoy is deliberately claimable by the same worker. Passing a token to
	// a task-ID consumer can succeed here; a not-found error cannot hide the bug.
	_, err := h.Store.DB().Exec(`INSERT INTO tasks(id,project_id,title,status,priority,assigned_to,claimed_by,claimed_at,created_at,updated_at)
 SELECT ?,project_id,'token decoy',status,priority,assigned_to,claimed_by,claimed_at,created_at,updated_at FROM tasks WHERE id=?`, lease.LeaseToken, taskID)
	if err != nil {
		t.Fatal(err)
	}
	response := h.Call(daemonproto.MethodWorkerProgress, hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 50, Message: "actual task only"})
	servertest.MustResultBytes(t, response)
	var count int
	if err = h.Store.DB().QueryRow(`SELECT COUNT(*) FROM task_progress WHERE task_id=?`, lease.LeaseToken).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 || !strings.Contains(h.LatestProgressNote(t, taskID), "actual task only") {
		t.Fatal("lease token reached task-ID consumer")
	}
	response = h.Call(daemonproto.MethodWorkerGateEvaluation, hostGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: lease.LeaseToken, GateName: "adversarial"}})
	if response.Error == nil {
		t.Fatal("bridge accepted lease token in task-ID slot")
	}
	if err = h.Store.DB().QueryRow(`SELECT COUNT(*) FROM task_progress WHERE task_id=?`, lease.LeaseToken).Scan(&count); err != nil || count != 0 {
		t.Fatal("task-ID refusal wrote decoy audit")
	}
}

func TestBridgeAckTokenTaskIDAdversarialGuard(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"actual task"}`), executor.TaskContract{}, "claude", nil)
	token := leaseTaskToken(h, t)
	if _, err := h.Store.DB().Exec(`INSERT INTO tasks(id,project_id,title,status,priority,assigned_to,claimed_by,claimed_at,created_at,updated_at)
 SELECT ?,project_id,'token decoy',status,priority,assigned_to,claimed_by,claimed_at,created_at,updated_at FROM tasks WHERE id=?`, token, taskID); err != nil {
		t.Fatal(err)
	}
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerAck, hostLeaseTokenParams{LeaseToken: token}))
	if taskClaimedBy(h, t, taskID) != servertest.WorkerID || taskClaimedBy(h, t, token) != "" {
		t.Fatal("ack passed a lease token to the task-ID consumer")
	}
}
