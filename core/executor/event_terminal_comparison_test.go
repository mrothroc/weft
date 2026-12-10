package executor

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestFrozenTerminalComparisonKeyOrderOnly(t *testing.T) {
	prepared := TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{Reason: "fixture", TaskSpec: json.RawMessage(fmt.Sprintf(`{"z":%d,"a":0}`, (1<<53)+1))}}
	incoming := prepared
	incoming.Event.TaskSpec = json.RawMessage(fmt.Sprintf(`{"a":0,"z":%d}`, (1<<53)+1))
	ctx := withPreparedRunEvent(t.Context(), prepared, workspaceResultEvidence{})
	if err := validatePreparedRunEvent(ctx, incoming); err != nil {
		t.Fatalf("key order alone refused unchanged payload: %v", err)
	}
	raw, err := json.Marshal(terminalEventPayload{TerminalPayload: incoming})
	if err != nil {
		t.Fatal(err)
	}
	source := &legacyProjectionSource{}
	sink := NewLegacyEventSink(eventTestBinding(), LegacyEventPorts{Source: source})
	if err := sink.deliverTerminal(ctx, RunEvent{Payload: raw}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(source.payload, prepared) {
		t.Fatal("canonical acceptance changed original frozen projection")
	}
}

func TestFrozenTerminalComparisonValueForgeryRefused(t *testing.T) {
	prepared := TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{Reason: "fixture", TaskSpec: json.RawMessage(fmt.Sprintf(`{"z":%d,"a":0}`, (1<<53)+1))}}
	// Object key order is identical. Only the large integer's value differs.
	forged := prepared
	forged.Event.TaskSpec = json.RawMessage(fmt.Sprintf(`{"z":%d,"a":0}`, 1<<53))
	ctx := withPreparedRunEvent(t.Context(), prepared, workspaceResultEvidence{})
	if err := validatePreparedRunEvent(ctx, forged); err == nil {
		t.Fatal("changed value admitted by frozen selection")
	}
	raw, err := json.Marshal(terminalEventPayload{TerminalPayload: forged})
	if err != nil {
		t.Fatal(err)
	}
	source := &legacyProjectionSource{}
	sink := NewLegacyEventSink(eventTestBinding(), LegacyEventPorts{Source: source})
	if err := sink.deliverTerminal(ctx, RunEvent{Payload: raw}); err == nil {
		t.Fatal("forged value reached physical reporter")
	}
	if source.payload.Kind != "" {
		t.Fatal("refused value was physically reported")
	}
}
