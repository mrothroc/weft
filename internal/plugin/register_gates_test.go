package plugin

import (
	"context"
	"encoding/json"
	"testing"
)

// TestRegisterBuiltinGates_ProtocolWiring verifies that RegisterBuiltinGates
// wires the "gates/evaluate" handler on the transport so that requests are
// dispatched to registered gates and produce valid responses. Gate behaviour
// (findings content, scoring) is tested in
// plugins/weft-local/gate_protocol_integration_test.go.
func TestRegisterBuiltinGates_ProtocolWiring(t *testing.T) {
	registry := newTestSDLCRegistry(t)
	transport := NewEmbeddedTransport()

	if err := RegisterBuiltinGates(transport, registry); err != nil {
		t.Fatalf("RegisterBuiltinGates: %v", err)
	}

	// Send a request for each gate; expect a non-error response with a
	// non-empty GateName field (proving the right gate was dispatched).
	gateTests := []struct {
		gateName  string
		wantGate  string
		inputJSON json.RawMessage
	}{
		{
			gateName:  "structural",
			wantGate:  "StructuralGate",
			inputJSON: json.RawMessage(`{"document":{"problem_analysis":"x"},"task_id":"t1"}`),
		},
		{
			gateName:  "static",
			wantGate:  "code-static",
			inputJSON: json.RawMessage(`{"files":[{"path":"f.go","content":"package main\n"}]}`),
		},
		{
			gateName:  "completeness",
			wantGate:  "plan-completeness",
			inputJSON: json.RawMessage(`{"tasks":[{"id":"t1","title":"T"}]}`),
		},
		{
			gateName:  "design-coverage",
			wantGate:  "plan-design-coverage",
			inputJSON: json.RawMessage(`{"tasks":[{"id":"t1","title":"T"}]}`),
		},
	}

	for _, tt := range gateTests {
		t.Run(tt.gateName, func(t *testing.T) {
			paramsJSON, err := json.Marshal(gateEvalParams{GateName: tt.gateName, Input: tt.inputJSON})
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}

			req := &Request{
				Type:      TypeRequest,
				Component: "gates",
				Method:    "evaluate",
				Params:    paramsJSON,
				RequestID: "test-" + tt.gateName,
			}

			resp, err := transport.Send(context.Background(), req)
			if err != nil {
				t.Fatalf("transport.Send error: %v", err)
			}

			if resp.RequestID != req.RequestID {
				t.Errorf("request_id = %q, want %q", resp.RequestID, req.RequestID)
			}

			var result GateHandlerResult
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				t.Fatalf("unmarshal result: %v", err)
			}

			if result.GateName != tt.wantGate {
				t.Errorf("gate_name = %q, want %q", result.GateName, tt.wantGate)
			}

			// Stub gates always return one finding.
			if len(result.Findings) == 0 {
				t.Error("expected findings from gate evaluation, got none")
			}

			// Disposition must be a valid value.
			if result.Disposition != "APPROVED" && result.Disposition != "NEEDS_REVISION" {
				t.Errorf("unexpected disposition %q", result.Disposition)
			}
		})
	}
}

// TestRegisterBuiltinGates_UnknownGateReturnsError verifies that requesting an
// unregistered gate name produces a protocol error.
func TestRegisterBuiltinGates_UnknownGateReturnsError(t *testing.T) {
	registry := newTestSDLCRegistry(t)
	transport := NewEmbeddedTransport()

	if err := RegisterBuiltinGates(transport, registry); err != nil {
		t.Fatalf("RegisterBuiltinGates: %v", err)
	}

	paramsJSON, _ := json.Marshal(gateEvalParams{GateName: "nonexistent", Input: json.RawMessage(`{}`)})
	req := &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    paramsJSON,
		RequestID: "unknown-gate",
	}

	// EmbeddedTransport converts handler errors into error-envelope responses.
	// We verify the response contains an error (non-nil Error field or zero Result).
	resp, err := transport.Send(context.Background(), req)
	// Either transport.Send itself errors, or the response carries an error payload.
	if err == nil && resp.Error == nil {
		t.Fatal("expected error response for unknown gate, got nil")
	}
}
