package daemoncontract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestWorkerTaskTokenCharacterization(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"ack", "progress", "output", "complete", "fail", "escalate", "gate"} {
		t.Run(operation, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			registerTestWorker(h, t)
			id, lease := h.LeaseAndAckTask(t)
			var row string
			if err := h.Store.DB().QueryRow(`SELECT id FROM task_queue WHERE task_id=?`, id).Scan(&row); err != nil {
				t.Fatal(err)
			}
			if lease.TaskID != id || lease.LeaseToken != row || row == id || lease.ExecutionID == "" {
				t.Fatalf("row token not distinct from task identity: %+v row=%q", lease, row)
			}
			binding, ok := h.Bindings[lease.LeaseToken]
			if !ok || binding.Lease == nil || binding.Lease.Token != row || binding.ExecutionID != lease.ExecutionID {
				t.Fatal("harness task/token binding convention changed")
			}
			var params any
			var method string
			switch operation {
			case "ack":
				method = daemonproto.MethodWorkerAck
				params = hostLeaseTokenParams{LeaseToken: lease.LeaseToken}
			case "progress":
				method = daemonproto.MethodWorkerProgress
				params = hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 50, Message: "characterization"}
			case "output":
				method = daemonproto.MethodWorkerOutput
				params = hostOutputParams{LeaseToken: lease.LeaseToken, Output: "characterization"}
			case "complete":
				servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerAck, hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
				method = coreproto.MethodWorkerComplete
				params = hostCompleteParams{LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}}
			case "fail":
				method = coreproto.MethodWorkerFail
				params = hostFailParams{LeaseToken: lease.LeaseToken, Reason: "characterization"}
			case "escalate":
				method = coreproto.MethodWorkerEscalate
				params = hostEscalateParams{LeaseToken: lease.LeaseToken, Event: executor.EscalationEvent{TaskID: id, Reason: executor.EscalationReasonHumanReviewRequest, Question: "characterization"}}
			case "gate":
				method = daemonproto.MethodWorkerGateEvaluation
				params = hostGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: id, Engine: "claude", GateName: "plan_structure", Attempt: 1, Passed: true}}
			}
			servertest.MustResultBytes(t, h.Call(method, params))
			final, err := h.TaskSvc.Get(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			switch operation {
			case "progress", "output":
				if !strings.Contains(h.LatestProgressNote(t, id), "characterization") {
					t.Fatal("resolved row token did not address progress record")
				}
			case "complete":
				if final.Status != model.TaskStatusCompleted || final.ClaimedBy != "" {
					t.Fatalf("completion/claim release targeted wrong task: %+v", final)
				}
				servertest.MustResultBytes(t, h.Call(method, params))
			case "fail", "escalate":
				expected := model.TaskStatusBlocked
				if operation == "escalate" {
					expected = model.TaskStatusEscalated
					if final.ClaimedBy != "" {
						t.Fatal("escalation retained claim")
					}
				}
				if final.Status != expected {
					t.Fatalf("terminal task identity/status changed: %+v", final)
				}
				var status string
				if err := h.Store.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, row).Scan(&status); err != nil || status != "failed" {
					t.Fatalf("resolved row token did not sweep row: %s %v", status, err)
				}
			case "gate":
				var audit struct {
					Kind   string                        `json:"kind"`
					Record executor.GateEvaluationRecord `json:"record"`
				}
				if err := json.Unmarshal([]byte(h.LatestProgressNote(t, id)), &audit); err != nil || audit.Kind != "gate_evaluation" || audit.Record.TaskID != id {
					t.Fatalf("gate harness addressed wrong task: %+v %v", audit, err)
				}
			}
		})
	}
}
