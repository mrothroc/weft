package daemoncontract_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestTerminalQueueFailureRollsBackTaskOutcome(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	taskID, lease := h.LeaseAndAckTask(t)
	before := taskClaimedBy(h, t, taskID)
	if _, err := h.Store.DB().Exec(`CREATE TRIGGER refuse_terminal_queue BEFORE UPDATE OF status ON task_queue WHEN NEW.status='completed' BEGIN SELECT RAISE(ABORT,'queue terminal refused'); END`); err != nil {
		t.Fatal(err)
	}
	response := h.Call(daemonproto.MethodWorkerComplete, hostCompleteParams{LeaseToken: lease.LeaseToken})
	if response.Error == nil {
		t.Fatal("accepted terminal report despite queue failure")
	}
	// A generic store failure is not an idempotent no-op: it must reach the
	// caller as INTERNAL and name the terminal queue write it refused.
	if response.Error.Code != "INTERNAL" || !strings.Contains(response.Error.Message, "terminal queue write failed") {
		t.Fatalf("queue failure surfaced as %s: %q, want INTERNAL naming the terminal queue write", response.Error.Code, response.Error.Message)
	}
	var status, queueStatus string
	if err := h.Store.DB().QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&queueStatus); err != nil {
		t.Fatal(err)
	}
	if status == "completed" || queueStatus != "leased" || taskClaimedBy(h, t, taskID) != before {
		t.Fatal("queue failure committed task terminal effects")
	}
}
