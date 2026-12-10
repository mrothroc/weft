package daemonproto

import (
	"encoding/json"

	"wefthq.dev/weft/core/plugin/transport"
)

// CodeCompletionEvidenceUnsupported is the provider's HTTP 422 code for a
// guarded run whose required engine has no completion-evidence support. The
// transport carries codes as arbitrary strings and the host's closed vocabulary
// is extended for it in internal/daemon/daemonproto, so the provider code is
// kept verbatim rather than collapsed onto INVALID_PARAMS.
//
// The dispatch-mode refusal keeps INVALID_PARAMS: the provider emits that code
// and the kind lives in the closed details.
const CodeCompletionEvidenceUnsupported = "COMPLETION_EVIDENCE_UNSUPPORTED"

// The dispatch-mode rule and its closed mode vocabulary.
const (
	DispatchModeRule = "dispatch_mode"
	DispatchModePoll = "poll"
	DispatchModePush = "push"
)

// ValidDispatchMode reports whether mode is in the closed dispatch-mode
// vocabulary.
func ValidDispatchMode(mode string) bool { return mode == DispatchModePoll || mode == DispatchModePush }

// DispatchCompletionEvidenceRefusal is the provider's typed details body for
// ErrorKindCompletionEvidenceUnsupported. Engine is the required engine name.
type DispatchCompletionEvidenceRefusal struct {
	ErrorKind string `json:"error_kind"`
	Engine    string `json:"engine"`
}

// DispatchModeRefusal is the provider's typed details body for
// ErrorKindDispatchModeUnsupported. Mode and SupportedModes come from the
// closed {poll, push} vocabulary. The minimal provider body today carries only
// error_kind and rule, so Mode and SupportedModes are optional on the wire; the
// future contract fills them and the decoder already validates them closed.
type DispatchModeRefusal struct {
	ErrorKind      string   `json:"error_kind"`
	Rule           string   `json:"rule"`
	Mode           string   `json:"mode,omitempty"`
	SupportedModes []string `json:"supported_modes,omitempty"`
}

// ValidCompletionEvidenceRefusal reports whether the typed body is closed and
// complete.
func ValidCompletionEvidenceRefusal(p DispatchCompletionEvidenceRefusal) bool {
	return p.ErrorKind == ErrorKindCompletionEvidenceUnsupported && validPlacementText(p.Engine, 128)
}

// ValidDispatchModeRefusal reports whether the typed body is closed and its
// optional mode vocabulary is valid.
func ValidDispatchModeRefusal(p DispatchModeRefusal) bool {
	if p.ErrorKind != ErrorKindDispatchModeUnsupported || p.Rule != DispatchModeRule {
		return false
	}
	if p.Mode != "" && !ValidDispatchMode(p.Mode) {
		return false
	}
	seen := map[string]bool{}
	for _, mode := range p.SupportedModes {
		if !ValidDispatchMode(mode) || seen[mode] {
			return false
		}
		seen[mode] = true
	}
	return true
}

// DecodeDispatchCompletionEvidenceRefusal decodes the provider's typed refusal
// from original protocol details. Unknown fields or an unknown kind are refused,
// and an error here is never the unavailability lead.
func DecodeDispatchCompletionEvidenceRefusal(pe *transport.ProtocolError) (DispatchCompletionEvidenceRefusal, error) {
	var p DispatchCompletionEvidenceRefusal
	if pe == nil || pe.Code != CodeCompletionEvidenceUnsupported {
		return p, LifecycleInvalid("completion_evidence_refusal")
	}
	raw, err := json.Marshal(pe.Details)
	if err != nil {
		return p, LifecycleInvalid("completion_evidence_details")
	}
	p, err = decodeLifecycle[DispatchCompletionEvidenceRefusal](raw)
	if err != nil {
		return p, err
	}
	if !ValidCompletionEvidenceRefusal(p) {
		return p, LifecycleInvalid("completion_evidence_shape")
	}
	return p, nil
}

// EncodeDispatchCompletionEvidenceRefusal builds the provider's typed refusal
// for the shared protocol.
func EncodeDispatchCompletionEvidenceRefusal(p DispatchCompletionEvidenceRefusal) (*transport.ProtocolError, error) {
	if !ValidCompletionEvidenceRefusal(p) {
		return nil, LifecycleInvalid("completion_evidence_shape")
	}
	return encodeGuardedRefusal(CodeCompletionEvidenceUnsupported, "the selected engine lacks completion-evidence support", p)
}

// DecodeDispatchModeRefusal decodes the provider's typed guarded dispatch-mode
// refusal. The minimal provider body (only error_kind and rule) stays valid.
func DecodeDispatchModeRefusal(pe *transport.ProtocolError) (DispatchModeRefusal, error) {
	var p DispatchModeRefusal
	if pe == nil || pe.Code != CodeInvalidParams {
		return p, LifecycleInvalid("dispatch_mode_refusal")
	}
	raw, err := json.Marshal(pe.Details)
	if err != nil {
		return p, LifecycleInvalid("dispatch_mode_details")
	}
	p, err = decodeLifecycle[DispatchModeRefusal](raw)
	if err != nil {
		return p, err
	}
	if !ValidDispatchModeRefusal(p) {
		return p, LifecycleInvalid("dispatch_mode_shape")
	}
	return p, nil
}

// EncodeDispatchModeRefusal builds the provider's typed dispatch-mode refusal.
func EncodeDispatchModeRefusal(p DispatchModeRefusal) (*transport.ProtocolError, error) {
	if !ValidDispatchModeRefusal(p) {
		return nil, LifecycleInvalid("dispatch_mode_shape")
	}
	return encodeGuardedRefusal(CodeInvalidParams, "guarded dispatch mode is unsupported", p)
}

// encodeGuardedRefusal marshals a closed typed body into protocol details. The
// body is already validated, so a marshal failure is an internal shape error.
func encodeGuardedRefusal(code, message string, body any) (*transport.ProtocolError, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, LifecycleInvalid("guarded_refusal_encoding")
	}
	var details map[string]any
	if json.Unmarshal(raw, &details) != nil {
		return nil, LifecycleInvalid("guarded_refusal_encoding")
	}
	return &transport.ProtocolError{Code: code, Message: message, Details: details}, nil
}
