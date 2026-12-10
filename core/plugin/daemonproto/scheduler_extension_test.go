package daemonproto

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestSchedulerGateEvaluationSemanticValidation(t *testing.T) {
	for _, id := range []string{"item", "", " "} {
		raw, err := json.Marshal(SchedulerGateEvaluationParams{Record: executor.GateEvaluationRecord{TaskID: id, GateReason: "missing evidence"}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeSchedulerGateEvaluationParams(raw)
		if id == "item" {
			if err != nil || got.Record.GateReason != "missing evidence" {
				t.Fatalf("scheduler record: %+v, %v", got, err)
			}
			continue
		}
		var pe *transport.ProtocolError
		if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.Details["rule"] != "lifecycle_shape" {
			t.Fatalf("invalid complete gate record accepted: %v", err)
		}
	}
}
func TestSchedulerGateCommandValidation(t *testing.T) {
	a := SchedulerAcquisition{AcquisitionID: "acquisition", TaskID: "task", RepoRoot: "/root", ProviderNamespace: "provider", Lease: SchedulerLeaseRef{Token: "token", Generation: "1"}}
	for _, id := range []string{"task", ""} {
		c := SchedulerLifecycleCommand{Kind: "gate_evaluation", Record: &executor.GateEvaluationRecord{TaskID: id}}
		_, err := SchedulerLifecycleCommandDigest(a, c)
		if (err == nil) != (id != "") {
			t.Fatalf("gate command identity validation changed: %v", err)
		}
	}
}

func TestSchedulerGateReasonChangesCommandDigest(t *testing.T) {
	a := SchedulerAcquisition{AcquisitionID: "acquisition", TaskID: "task", RepoRoot: "/root", ProviderNamespace: "provider", Lease: SchedulerLeaseRef{Token: "token", Generation: "1"}}
	command := SchedulerLifecycleCommand{Kind: "gate_evaluation", Record: &executor.GateEvaluationRecord{TaskID: "task"}}
	legacy, err := SchedulerLifecycleCommandDigest(a, command)
	if err != nil {
		t.Fatal(err)
	}
	command.Record.GateReason = "missing evidence"
	digest, err := SchedulerLifecycleCommandDigest(a, command)
	if err != nil || digest == legacy {
		t.Fatalf("reason missing from command digest: %s, %v", digest, err)
	}
	raw, err := json.Marshal(SchedulerLifecycleApplyParams{
		Version: 1, Acquisition: a, Command: command, EffectID: "effect", CommandDigest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeSchedulerLifecycleApplyParams(raw)
	if err != nil || got.Command.Record == nil || got.Command.Record.GateReason != command.Record.GateReason {
		t.Fatalf("scheduler apply round trip: %+v, %v", got, err)
	}

}
