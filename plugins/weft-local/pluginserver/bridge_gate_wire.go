package pluginserver

import (
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/gate"
)

type gateEvaluateParams struct {
	GateName         string          `json:"gate_name"`
	EvidenceJSON     string          `json:"evidence_json"`
	LeaseRootContext json.RawMessage `json:"lease_root_context,omitempty"`
}

type gateEvaluateResponse struct {
	NotApplicable        bool            `json:"not_applicable,omitempty"`
	EvaluationSkipped    bool            `json:"evaluation_skipped,omitempty"`
	NoChangeValidated    bool            `json:"no_change_validated,omitempty"`
	Evidence             json.RawMessage `json:"evidence,omitempty"`
	ViolationAnnotations []any           `json:"violation_annotations,omitempty"`
	Passed               bool            `json:"passed"`
	GateName             string          `json:"gate_name"`
	GateType             string          `json:"gate_type"`
	Diagnostic           string          `json:"diagnostic,omitempty"`
	Reason               string          `json:"reason,omitempty"`
	Violations           json.RawMessage `json:"violations"`
}

// rawEvidenceBytes extracts the JSON evidence bytes from the StageOutput.Data
// shapes the handlers produce (json.RawMessage from gatesEvaluateHandler /
// workflowsTransitionHandler).
func rawEvidenceBytes(data any) ([]byte, bool) {
	switch v := data.(type) {
	case json.RawMessage:
		return v, true
	case []byte:
		return v, true
	case string:
		return []byte(v), true
	default:
		return nil, false
	}
}

// unmarshalFlexibleInput decodes StageOutput.Data into T, accepting the several
// shapes the gate pipeline produces: an already-typed T (or *T), or the JSON
// byte shapes (json.RawMessage / []byte / string) that rawEvidenceBytes
// recognizes. Centralizing the type-switch keeps every gate's input decoding
// consistent and avoids per-gate re-implementations of the same logic.
func unmarshalFlexibleInput[T any](data any) (T, error) {
	var zero T
	switch v := data.(type) {
	case T:
		return v, nil
	case *T:
		if v == nil {
			return zero, fmt.Errorf("input is nil")
		}
		return *v, nil
	}
	raw, ok := rawEvidenceBytes(data)
	if !ok {
		return zero, fmt.Errorf("unsupported data type %T; expected %T or JSON", data, zero)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, fmt.Errorf("cannot unmarshal %T: %w", data, err)
	}
	return out, nil
}

// marshalViolations serializes violations in the canonical neutral shape —
// gate.Violation is an alias for core/result.Violation, whose JSON tags
// (type, description, severity and optional remedy) ARE the wire contract. A nil slice is
// normalized to [] so the "violations" field is always an array, never null.
func marshalViolations(violations []gate.Violation) (json.RawMessage, error) {
	if violations == nil {
		violations = []gate.Violation{}
	}
	data, err := json.Marshal(violations)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data), nil
}
