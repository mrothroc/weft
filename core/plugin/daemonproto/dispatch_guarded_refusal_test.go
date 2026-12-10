package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestDispatchGuardedRefusalRoundTrip(t *testing.T) {
	completion := DispatchCompletionEvidenceRefusal{ErrorKind: ErrorKindCompletionEvidenceUnsupported, Engine: "codex"}
	pe, err := EncodeDispatchCompletionEvidenceRefusal(completion)
	if err != nil {
		t.Fatal(err)
	}
	if pe.Code != CodeCompletionEvidenceUnsupported || pe.ErrorKind() != ErrorKindCompletionEvidenceUnsupported {
		t.Fatalf("completion wire = %s/%s", pe.Code, pe.ErrorKind())
	}
	got, err := DecodeDispatchCompletionEvidenceRefusal(pe)
	if err != nil {
		t.Fatal(err)
	}
	if got != completion {
		t.Fatalf("completion round trip = %+v want %+v", got, completion)
	}

	mode := DispatchModeRefusal{ErrorKind: ErrorKindDispatchModeUnsupported, Rule: DispatchModeRule, Mode: DispatchModePush, SupportedModes: []string{DispatchModePoll}}
	pe, err = EncodeDispatchModeRefusal(mode)
	if err != nil {
		t.Fatal(err)
	}
	if pe.Code != CodeInvalidParams || pe.ErrorKind() != ErrorKindDispatchModeUnsupported {
		t.Fatalf("mode wire = %s/%s", pe.Code, pe.ErrorKind())
	}
	modeGot, err := DecodeDispatchModeRefusal(pe)
	if err != nil {
		t.Fatal(err)
	}
	if modeGot.ErrorKind != mode.ErrorKind || modeGot.Rule != mode.Rule || modeGot.Mode != mode.Mode || len(modeGot.SupportedModes) != 1 || modeGot.SupportedModes[0] != DispatchModePoll {
		t.Fatalf("mode round trip = %+v want %+v", modeGot, mode)
	}
}

// The minimal provider dispatch-mode body today carries only error_kind and
// rule; the typed decoder must keep that exact body valid while the future
// contract adds mode.
func TestDispatchModeRefusalDecodesMinimalProviderBody(t *testing.T) {
	pe := &transport.ProtocolError{Code: CodeInvalidParams, Message: "guarded push dispatch is unsupported", Details: map[string]any{"error_kind": ErrorKindDispatchModeUnsupported, "rule": DispatchModeRule}}
	got, err := DecodeDispatchModeRefusal(pe)
	if err != nil {
		t.Fatal(err)
	}
	if got.ErrorKind != ErrorKindDispatchModeUnsupported || got.Rule != DispatchModeRule || got.Mode != "" || len(got.SupportedModes) != 0 {
		t.Fatalf("minimal provider body decoded = %+v", got)
	}
}

func TestDispatchGuardedRefusalRefusesOpenOrInvalid(t *testing.T) {
	completionWire := func(details map[string]any, code string) *transport.ProtocolError {
		return &transport.ProtocolError{Code: code, Message: "refused", Details: details}
	}
	for _, tc := range []struct {
		name string
		pe   *transport.ProtocolError
	}{
		{"completion-unknown-kind", completionWire(map[string]any{"error_kind": "unknown", "engine": "codex"}, CodeCompletionEvidenceUnsupported)},
		{"completion-extra-field", completionWire(map[string]any{"error_kind": ErrorKindCompletionEvidenceUnsupported, "engine": "codex", "extra": 1}, CodeCompletionEvidenceUnsupported)},
		{"completion-empty-engine", completionWire(map[string]any{"error_kind": ErrorKindCompletionEvidenceUnsupported, "engine": ""}, CodeCompletionEvidenceUnsupported)},
		{"completion-control-engine", completionWire(map[string]any{"error_kind": ErrorKindCompletionEvidenceUnsupported, "engine": "bad\nengine"}, CodeCompletionEvidenceUnsupported)},
		{"completion-long-engine", completionWire(map[string]any{"error_kind": ErrorKindCompletionEvidenceUnsupported, "engine": strings.Repeat("a", 129)}, CodeCompletionEvidenceUnsupported)},
		{"completion-wrong-code", completionWire(map[string]any{"error_kind": ErrorKindCompletionEvidenceUnsupported, "engine": "codex"}, transport.ProtocolCodeConflict)},
		{"completion-nil", nil},
		{"mode-unknown-kind", completionWire(map[string]any{"error_kind": "unknown", "rule": DispatchModeRule}, CodeInvalidParams)},
		{"mode-extra-field", completionWire(map[string]any{"error_kind": ErrorKindDispatchModeUnsupported, "rule": DispatchModeRule, "extra": 1}, CodeInvalidParams)},
		{"mode-wrong-rule", completionWire(map[string]any{"error_kind": ErrorKindDispatchModeUnsupported, "rule": "other"}, CodeInvalidParams)},
		{"mode-invalid", completionWire(map[string]any{"error_kind": ErrorKindDispatchModeUnsupported, "rule": DispatchModeRule, "mode": "batch"}, CodeInvalidParams)},
		{"mode-invalid-supported", completionWire(map[string]any{"error_kind": ErrorKindDispatchModeUnsupported, "rule": DispatchModeRule, "mode": DispatchModePush, "supported_modes": []any{"batch"}}, CodeInvalidParams)},
		{"mode-duplicate-supported", completionWire(map[string]any{"error_kind": ErrorKindDispatchModeUnsupported, "rule": DispatchModeRule, "supported_modes": []any{DispatchModePoll, DispatchModePoll}}, CodeInvalidParams)},
		{"mode-wrong-code", completionWire(map[string]any{"error_kind": ErrorKindDispatchModeUnsupported, "rule": DispatchModeRule}, transport.ProtocolCodeConflict)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeDispatchCompletionEvidenceRefusal(tc.pe); err == nil {
				t.Fatal("open completion refusal admitted")
			}
			if _, err := DecodeDispatchModeRefusal(tc.pe); err == nil {
				t.Fatal("open dispatch-mode refusal admitted")
			}
		})
	}
	// A malformed encode input must be refused, not emitted.
	if _, err := EncodeDispatchCompletionEvidenceRefusal(DispatchCompletionEvidenceRefusal{ErrorKind: ErrorKindCompletionEvidenceUnsupported}); err == nil {
		t.Fatal("completion encoder accepted a missing engine")
	}
	if _, err := EncodeDispatchModeRefusal(DispatchModeRefusal{ErrorKind: ErrorKindDispatchModeUnsupported, Rule: DispatchModeRule, Mode: "batch"}); err == nil {
		t.Fatal("mode encoder accepted an invalid mode")
	}
}

// The completion-evidence refusal keeps the provider's custom code only if the
// transport's known-code list and the host's closed vocabulary accept it.
func TestDispatchGuardedRefusalCodesArePinnable(t *testing.T) {
	pe, err := EncodeDispatchCompletionEvidenceRefusal(DispatchCompletionEvidenceRefusal{ErrorKind: ErrorKindCompletionEvidenceUnsupported, Engine: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pe)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"code":"`+CodeCompletionEvidenceUnsupported+`"`) {
		t.Fatalf("completion code not on the wire: %s", raw)
	}
}
