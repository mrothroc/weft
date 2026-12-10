package conformancetest

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// CheckGuardedRefusalConformance pins the closed encode/decode contract for the
// provider's typed guarded-dispatch refusals. It sits beside the lifecycle
// refusal cases because both are protocol errors a provider returns and the
// host must decode without treating an unavailable capability as the cause.
func CheckGuardedRefusalConformance(t *testing.T) {
	t.Helper()
	completion := daemonproto.DispatchCompletionEvidenceRefusal{ErrorKind: daemonproto.ErrorKindCompletionEvidenceUnsupported, Engine: "codex"}
	pe, err := daemonproto.EncodeDispatchCompletionEvidenceRefusal(completion)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := daemonproto.DecodeDispatchCompletionEvidenceRefusal(pe); err != nil || decoded != completion {
		t.Fatalf("completion refusal round trip = %+v, %v", decoded, err)
	}
	mode := daemonproto.DispatchModeRefusal{ErrorKind: daemonproto.ErrorKindDispatchModeUnsupported, Rule: daemonproto.DispatchModeRule, Mode: daemonproto.DispatchModePush, SupportedModes: []string{daemonproto.DispatchModePoll}}
	pe, err = daemonproto.EncodeDispatchModeRefusal(mode)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := daemonproto.DecodeDispatchModeRefusal(pe); err != nil || decoded.ErrorKind != mode.ErrorKind || decoded.Rule != mode.Rule || decoded.Mode != mode.Mode || len(decoded.SupportedModes) != 1 || decoded.SupportedModes[0] != daemonproto.DispatchModePoll {
		t.Fatalf("dispatch-mode refusal round trip = %+v, %v", decoded, err)
	}
	// The minimal provider body names only the kind and rule.
	var minimal struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal([]byte(`{"code":"INVALID_PARAMS","message":"guarded push dispatch is unsupported","details":{"error_kind":"dispatch_mode_unsupported","rule":"dispatch_mode"}}`), &minimal); err != nil {
		t.Fatal(err)
	}
	decoded, err := daemonproto.DecodeDispatchModeRefusal(&transport.ProtocolError{Code: minimal.Code, Message: minimal.Message, Details: minimal.Details})
	if err != nil || decoded.ErrorKind != daemonproto.ErrorKindDispatchModeUnsupported || decoded.Rule != daemonproto.DispatchModeRule {
		t.Fatalf("minimal provider dispatch-mode body refused: %+v, %v", decoded, err)
	}
}
