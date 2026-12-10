package executor

import (
	"encoding/json"
	"testing"
)

func TestOutsideDecisionFacts(t *testing.T) {
	for _, kind := range []string{OutsideDecisionSelected, OutsideDecisionDeliveryConfirmed} {
		if RunEventDurability(kind) != "required" {
			t.Fatalf("%s can lose required evidence", kind)
		}
	}
	// A selected outcome is execution evidence. Mutable owner lifecycle fields refuse.
	raw := []byte(`{"outcome_id":"outcome-fixture","outcome_kind":"outside_decision_required","source_binding":{"kind":"worker"},"provider_namespace":"ns-fixture","entity_ref":"item-fixture","request_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","payload_ref":"private-fixture"}`)
	if _, err := DecodeOutsideDecisionSelected(raw); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"status", "answer", "resolved_at"} {
		fields[key] = json.RawMessage(`"mutable"`)
		b, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeOutsideDecisionSelected(b); err == nil {
			t.Fatalf("core accepted %s", key)
		}
		delete(fields, key)
	}
}
