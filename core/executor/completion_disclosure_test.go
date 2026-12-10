package executor

import (
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestCompletionUnavailableFactsRoundTrip(t *testing.T) {
	original := Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true, Completion: &CompletionSummary{UnavailableGates: []UnavailableGateSummary{{GateName: "fixture", FromState: "working", ToState: "done", Attempt: 2, UnavailabilityClass: gate.UnavailabilityUnresolved, UnavailableReason: "provider_unavailable", PolicyAction: "pass"}}}}}}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var frozen Finalization
	if err := json.Unmarshal(data, &frozen); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original.Payload.Result.Completion, frozen.Payload.Result.Completion) {
		t.Fatalf("terminal snapshot lost typed facts: %s", data)
	}
	original.Payload.Result.Completion.UnavailableGates[0].GateName = "mutated"
	if frozen.Payload.Result.Completion.UnavailableGates[0].GateName != "fixture" {
		t.Fatal("frozen terminal facts alias original")
	}
}
