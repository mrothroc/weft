package executor

import (
	"encoding/json"
	"testing"
)

// TestEventDiagnosticSlotReleasedBeforeReturn proves the diagnostic worker
// frees its in-flight slot before it signals completion, so an immediately
// following best-effort delivery cannot see "delivery still in flight".
func TestEventDiagnosticSlotReleasedBeforeReturn(t *testing.T) {
	sink := &eventTestSink{}
	session, err := NewRunEventSession(eventTestBinding(), sink, 1)
	if err != nil {
		t.Fatal(err)
	}
	held := false
	session.diagnosticTestHook = func() { held = len(session.diagnosticIO) != 0 }
	if _, err := session.Deliver(t.Context(), RunEvent{Kind: "output_tail", Payload: json.RawMessage(`{"Output":"one"}`)}); err != nil {
		t.Fatal(err)
	}
	if held {
		t.Fatal("diagnostic slot still held when completion was signalled")
	}
	if len(session.diagnosticIO) != 0 {
		t.Fatal("diagnostic slot still held at Deliver return")
	}
	if _, err := session.Deliver(t.Context(), RunEvent{Kind: "output_tail", Payload: json.RawMessage(`{"Output":"two"}`)}); err != nil {
		t.Fatalf("immediate diagnostic delivery failed: %v", err)
	}
}
