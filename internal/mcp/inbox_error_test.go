package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestInboxReaderCompatibility(t *testing.T) {
	for _, raw := range []string{
		`{"code":"CONFLICT","message":"busy"}`,
		`{"code":"CONFLICT","message":"busy","details":{"error_kind":"decision_inbox_busy","store":"daemon.db/decision_inbox","remaining_budget_ms":0}}`,
	} {
		var pe transport.ProtocolError
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&pe); err != nil || pe.Code != "CONFLICT" {
			t.Fatalf("decoder: %+v %v", pe, err)
		}
	}
}

func TestInboxBusyWire(t *testing.T) {
	for _, v := range []any{float64(13), -1, 0.1, 2001, "bad"} {
		pe := &transport.ProtocolError{Code: "CONFLICT", Message: "private", Details: map[string]any{"error_kind": "decision_inbox_busy", "store": "sdlc.db", "remaining_budget_ms": v, "hidden": "private"}}
		raw, err := json.Marshal(inboxBusyResult(pe))
		if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "decision_inbox_busy") != (v == float64(13)) {
			t.Fatalf("value %v: %s %v", v, raw, err)
		}
	}
}

func TestInboxBusyStoreAllowlist(t *testing.T) {
	pe := &transport.ProtocolError{Code: "CONFLICT", Message: "private", Details: map[string]any{"error_kind": "decision_inbox_busy", "store": "private/sdlc.db", "remaining_budget_ms": 1}}
	raw, err := json.Marshal(inboxBusyResult(pe))
	if err != nil || strings.Contains(string(raw), "private") || !strings.Contains(string(raw), "INTERNAL") {
		t.Fatalf("unsafe store: %s %v", raw, err)
	}
}
