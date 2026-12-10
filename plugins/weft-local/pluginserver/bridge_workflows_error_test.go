package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

type structuredErrorGate struct{}

func (structuredErrorGate) Name() string        { return "structured_error" }
func (structuredErrorGate) Type() gate.GateType { return gate.Deterministic }
func (structuredErrorGate) Check(context.Context, gate.StageOutput) (gate.GateResult, error) {
	return gate.GateResult{}, &jsonstrict.Error{Rule: "fold_duplicate", Path: "$"}
}

// TestWorkflowsTransitionBridgesStructuredGateError drives a structured gate
// error through the real workflows.transition stdio envelope. Without the
// bridgeHandlerErrors wrap, the raw jsonstrict error would reach the server as
// an untyped failure and collapse to INTERNAL at the wire.
func TestWorkflowsTransitionBridgesStructuredGateError(t *testing.T) {
	t.Parallel()
	workflow := `
process: {name: structured-gate-error, version: "1.0"}
states:
  - {name: pending}
  - {name: done, terminal: true, terminal_kind: success}
initial: pending
transitions:
  - {from: pending, to: [done]}
universal_transitions: []
gate_bindings:
  - transition: {from: pending, to: done}
    gate: structured_error
    auto: true
preconditions: []
gates:
  structured_error: {}
params: {claim_timeout: 30m, max_attempts: 1}
`
	params, err := json.Marshal(map[string]string{
		"workflow_yaml": workflow,
		"from":          "pending",
		"to":            "done",
		"evidence_json": "{}",
	})
	if err != nil {
		t.Fatal(err)
	}

	registry := NewRegistry()
	registry.Register("workflows", "transition", workflowsTransitionHandler(map[string]gate.Gate{
		"structured_error": structuredErrorGate{},
	}))
	server := NewServer("fixture", "test", []string{"workflows"}, registry)

	request := transport.Request{
		Type:      transport.TypeRequest,
		RequestID: "transition",
		Component: "workflows",
		Method:    "transition",
		Params:    params,
	}
	var output bytes.Buffer
	if err := transport.NewWriter(&output).WriteFrame(server.dispatchRequest(t.Context(), request)); err != nil {
		t.Fatal(err)
	}
	frame, err := transport.NewReader(&output).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err := json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	if response.Error == nil {
		t.Fatal("expected a protocol error, got none")
	}
	if response.Error.Code != transport.ProtocolCodeInvalid {
		t.Fatalf("wire code = %q, want %q (not %q)", response.Error.Code, transport.ProtocolCodeInvalid, transport.ProtocolCodeInternalFallback)
	}
	if got := response.Error.Details["error_kind"]; got != "strict_json_upgrade_required" {
		t.Fatalf("Details[error_kind] = %v, want \"strict_json_upgrade_required\"", got)
	}
}
