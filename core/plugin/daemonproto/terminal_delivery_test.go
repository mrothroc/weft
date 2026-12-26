package daemonproto

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestCompleteRefusalReasonBoundary(t *testing.T) {
	for _, reason := range []string{
		"evidence_required",
		"invalid_evidence",
		"execution_failed",
		"result_required",
		"provider rejected completion: missing acceptance evidence",
		"拒否: 证据不足 — ok",
		strings.Repeat("a", 256),
	} {
		t.Run("valid/"+reason, func(t *testing.T) {
			wire := EncodeWorkerCompleteRefusal(reason)
			if wire.Code != codeCompleteDelivery {
				t.Fatalf("valid reason %q encoded as %s: %v", reason, wire.Code, wire)
			}
			decoded := DecodeWorkerCompleteDeliveryError(wire)
			refusal, ok := decoded.(*completeRefusal)
			if !ok || !refusal.TerminalReportUnsubmitted() || refusal.TerminalReportRejectionReason() != reason {
				t.Fatalf("valid reason %q decoded as %#v", reason, decoded)
			}
		})
	}
	for name, reason := range map[string]string{
		"empty":            "",
		"over_256_bytes":   strings.Repeat("a", 257),
		"invalid_utf8":     string([]byte{0xff}),
		"newline_control":  "reason\nnext",
		"nul_control":      "reason\x00next",
		"delete_control":   "reason\x7fnext",
		"unicode_control":  "reason\u0085next",
		"carriage_control": "reason\rnext",
	} {
		t.Run("invalid/"+name, func(t *testing.T) {
			wire := EncodeWorkerCompleteRefusal(reason)
			if wire.Code == codeCompleteDelivery {
				t.Fatalf("invalid reason %q encoded as refusal: %v", reason, wire)
			}
			malformed := &transport.ProtocolError{
				Code:    codeCompleteDelivery,
				Message: "completion refused",
				Details: map[string]any{"error_kind": "rejected", "reason": reason},
			}
			decoded := DecodeWorkerCompleteDeliveryError(malformed)
			if decoded != malformed {
				t.Fatalf("invalid reason %q decoded as %#v", reason, decoded)
			}
		})
	}
	t.Run("extra_detail", func(t *testing.T) {
		malformed := &transport.ProtocolError{
			Code:    codeCompleteDelivery,
			Message: "completion refused",
			Details: map[string]any{"error_kind": "rejected", "reason": "execution_failed", "extra": true},
		}
		if decoded := DecodeWorkerCompleteDeliveryError(malformed); decoded != malformed {
			t.Fatalf("extra detail decoded as %#v", decoded)
		}
	})
}
