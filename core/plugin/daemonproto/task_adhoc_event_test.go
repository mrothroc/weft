package daemonproto

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func escalationReceiptFixture(t *testing.T) (TaskAdhocParams, TaskAdhocReceipt) {
	t.Helper()
	p := taskAdhocWireFixture(t)
	p.Operation.Kind = "escalate"
	event := &executor.EscalationEvent{TaskID: p.Intent.Authority.TaskRef, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Choose a path", TaskSpec: json.RawMessage(`{"a":1,"b":2}`)}
	var err error
	p.Intent.Command, err = json.Marshal(TaskAdhocCommand{Message: event.Reason, Event: event})
	if err != nil {
		t.Fatal(err)
	}
	receipt := TaskAdhocReceipt{Version: 1, OperationID: p.Operation.ID, BindingID: p.Intent.BindingID, ReservationID: p.Intent.ReservationID, TaskRef: p.Intent.Authority.TaskRef, ActorID: p.Intent.ActorID, StoreID: p.Intent.StoreID, Run: p.Intent.Authority.Run, Kind: "escalate", Digest: p.Operation.Digest, Phase: "closing", Event: event}
	return p, receipt
}
func TestTaskAdhocReceiptEventIntegrity(t *testing.T) {
	for _, kind := range []string{"question", "reason", "missing", "alternate-phase", "large-integer", "diagnostic"} {
		t.Run(kind, func(t *testing.T) {
			p, receipt := escalationReceiptFixture(t)
			event := *receipt.Event
			receipt.Event = &event
			switch kind {
			case "diagnostic":
				event.Diagnostic = &executor.FailureDiagnostic{Reason: "altered", Message: "forged"}
			case "question":
				event.Question = "forged"
			case "reason":
				event.Reason = "forged"
			case "missing":
				receipt.Event = nil
			case "alternate-phase":
				receipt.Phase = "closed"
				receipt.Event = nil
			case "large-integer":
				original := event
				original.TaskSpec = json.RawMessage(`{"counter":` + strconv.FormatUint(uint64(1)<<53, 10) + `}`)
				var err error
				p.Intent.Command, err = json.Marshal(TaskAdhocCommand{Event: &original})
				if err != nil {
					t.Fatal(err)
				}
				event.TaskSpec = json.RawMessage(`{"counter":` + strconv.FormatUint((uint64(1)<<53)+1, 10) + `}`)
			}
			raw, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeArchivedTaskAdhocReceipt(raw, p); err == nil {
				t.Fatal("changed escalation receipt admitted")
			}
		})
	}
}
func TestTaskAdhocReceiptEventKeyOrderAccepted(t *testing.T) {
	p, receipt := escalationReceiptFixture(t)
	event := *receipt.Event
	event.TaskSpec = json.RawMessage(`{"b":2,"a":1}`)
	receipt.Event = &event
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeArchivedTaskAdhocReceipt(raw, p); err != nil {
		t.Fatalf("equivalent task-spec object refused: %v", err)
	}
}
func TestTaskAdhocLegacyEscalationReceiptAccepted(t *testing.T) {
	p, receipt := escalationReceiptFixture(t)
	p.Intent.Command = json.RawMessage(`{"message":"legacy reason"}`)
	receipt.Event = nil
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeArchivedTaskAdhocReceipt(raw, p); err != nil {
		t.Fatal(err)
	}
	command, err := DecodeTaskAdhocCommand(p.Intent.Command)
	if err != nil || command.Message != "legacy reason" || command.Event != nil {
		t.Fatalf("legacy command changed: %+v %v", command, err)
	}
}

func TestTaskAdhocGateReason(t *testing.T) {
	for _, reason := range []string{"", "missing evidence"} {
		raw, err := json.Marshal(TaskAdhocCommand{Gate: &executor.GateEvaluationRecord{TaskID: "task", SchemaVersion: 1, GateReason: reason}})
		if err != nil {
			t.Fatal(err)
		}
		command, err := DecodeTaskAdhocCommand(raw)
		if err != nil || command.Gate == nil || command.Gate.GateReason != reason {
			t.Fatalf("gate reason decode: %+v, %v", command, err)
		}
		if reason != "" {
			alias := bytes.Replace(raw, []byte(`"gate_reason"`), []byte(`"GateReason"`), 1)
			if _, err := DecodeTaskAdhocCommand(alias); err == nil {
				t.Fatal("accepted a gate reason alias")
			}
		}
	}
}
