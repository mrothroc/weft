package executor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestLegacyEventSinkNilSourceRefused proves a sink with no task source refuses
// every source-dependent kind instead of panicking.
func TestLegacyEventSinkNilSourceRefused(t *testing.T) {
	binding := eventTestBinding()
	sink := NewLegacyEventSink(binding, LegacyEventPorts{})
	ctx := WithLeaseBinding(t.Context(), binding)
	now := time.Now().UTC()
	for _, tc := range []struct{ kind, payload string }{
		{"lease_ack", `{}`},
		{"progress", `{"percentage":1}`},
		{"terminal_outcome", `{}`},
	} {
		e := RunEvent{SchemaVersion: 1, RunID: binding.Run.RunID, Attempt: binding.Run.Attempt, EventID: "e-" + tc.kind, Producer: "host", Sequence: 1, LeaseGeneration: binding.Lease.Generation, Kind: tc.kind, Timestamp: now, EvidenceLevel: "host-observed", Durability: RunEventDurability(tc.kind), Payload: json.RawMessage(tc.payload)}
		_, err := sink.Deliver(ctx, e)
		if err == nil || !strings.Contains(err.Error(), "task source capability unavailable") {
			t.Fatalf("%s with nil source: %v", tc.kind, err)
		}
	}
}
