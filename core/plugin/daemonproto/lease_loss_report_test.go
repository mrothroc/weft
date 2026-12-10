package daemonproto

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

// TestDecodeLeaseLossReportError pins the transform-only contract: the new
// loss-report code decodes its facts, and an unrecognized, absent or malformed
// code is returned unchanged so decoding never refuses or drops a loss report.
func TestDecodeLeaseLossReportError(t *testing.T) {
	for _, category := range []string{"store_busy", "deadline_exceeded", "context_canceled"} {
		wire := LeaseLossReportFailure("lease_loss", category)
		decoded := DecodeLeaseLossReportError(wire)
		facts, ok := decoded.(*LeaseLossReportError)
		if !ok {
			t.Fatalf("category %s: decoded %T, want *LeaseLossReportError", category, decoded)
		}
		if facts.Phase != "lease_loss" || facts.Category != category || facts.Outcome != "not_recorded" {
			t.Fatalf("category %s: facts=%+v", category, facts)
		}
		if !errors.Is(decoded, wire) {
			t.Fatalf("category %s: decoded facts dropped the wire cause", category)
		}
	}

	internal := &transport.ProtocolError{Code: CodeInternal, Message: "internal"}
	unknown := &transport.ProtocolError{Code: "SOMETHING_ELSE", Message: "unknown"}
	malformed := &transport.ProtocolError{Code: CodeLossReportUnavailable, Message: "malformed", Details: map[string]any{"phase": "lease_loss", "category": "store_busy", "outcome": "wrong"}}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"internal", internal},
		{"unknown", unknown},
		{"malformed", malformed},
		{"non-wire", errors.New("not a wire error")},
	} {
		got := DecodeLeaseLossReportError(tc.err)
		if tc.err == nil {
			if got != nil {
				t.Fatalf("%s: got %v want nil", tc.name, got)
			}
			continue
		}
		if got != tc.err {
			t.Fatalf("%s: decoder changed %T/%v into %T/%v", tc.name, tc.err, tc.err, got, got)
		}
	}
}
