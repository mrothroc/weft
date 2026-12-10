package scheduler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestLocalTaskSourceUnavailableDisclosure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	updater := &mockTaskUpdater{}
	publisher := &mockPublisher{}
	source := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})
	source.SetEventPublisher(publisher)
	facts := []executor.UnavailableGateSummary{
		{GateName: "first", FromState: "working", ToState: "checking", Attempt: 2, UnavailabilityClass: gate.UnavailabilityUnresolved, UnavailableReason: "provider_unavailable", PolicyAction: "pass"},
		{GateName: "second", FromState: "checking", ToState: "done", Attempt: 1, UnavailabilityClass: gate.UnavailabilityUnavailable, UnavailableReason: "transport_failure", PolicyAction: "pass"},
	}
	if err := source.Complete(context.Background(), "fixture", executor.RunResult{Success: true, Completion: &executor.CompletionSummary{UnavailableGates: facts}}); err != nil {
		t.Fatal(err)
	}
	if len(updater.completeCalls) != 1 || len(publisher.events) != 1 {
		t.Fatal("missing durable summary/event")
	}
	summary := updater.completeCalls[0].summary
	for _, value := range []string{`gate_name="first"`, `gate_name="second"`, `from_state="working"`, `to_state="checking"`, "attempt=2", "unavailability_class=unresolved", "unavailability_class=unavailable", `unavailable_reason="provider_unavailable"`, `unavailable_reason="transport_failure"`, "policy_action=pass"} {
		if !strings.Contains(summary, value) {
			t.Errorf("terminal summary omitted %s: %s", value, summary)
		}
	}
	raw, err := json.Marshal(publisher.events[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, fact := range facts {
		encoded, err := json.Marshal(fact)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), string(encoded)) {
			t.Errorf("completion event omitted typed fact %s: %s", encoded, raw)
		}
	}
	if !strings.Contains(string(raw), `"unavailable_gates"`) {
		t.Fatalf("missing named event list: %s", raw)
	}
}
