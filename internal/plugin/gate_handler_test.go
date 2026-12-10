package plugin

import (
	"context"
	"encoding/json"
	"testing"
)

// gateEvalParams mirrors the JSON structure the handler expects (test-local alias for gateEvalRequest).
type gateEvalParams struct {
	GateName string          `json:"gate_name"`
	Input    json.RawMessage `json:"input"`
}

func findingString(f map[string]any, key string) string {
	v, _ := f[key].(string)
	return v
}

// TestGateProtocolHandler_DesignGate verifies protocol dispatch to the design/structural
// gate, using the stub registry (newTestSDLCRegistry). Behavioral assertions (e.g.
// zero findings for a complete design) live in
// plugins/weft-local/gate_protocol_integration_test.go where real gate logic is tested.
func TestGateProtocolHandler_DesignGate(t *testing.T) {
	handler := NewGateHandler(newTestSDLCRegistry(t))

	inputJSON := json.RawMessage(`{"document":{"problem_analysis":"some analysis"},"task_id":"task-1"}`)
	params, _ := json.Marshal(gateEvalParams{GateName: "structural", Input: inputJSON})

	resultJSON, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	var result GateHandlerResult
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	if result.GateName != "StructuralGate" {
		t.Errorf("gate_name = %q, want %q", result.GateName, "StructuralGate")
	}

	if len(result.Findings) == 0 {
		t.Fatal("expected findings from stub gate, got none")
	}

	// Stub always returns a Completeness finding.
	hasMissing := false
	for _, f := range result.Findings {
		if findingString(f, "category") == "Completeness" {
			hasMissing = true
		}
	}
	if !hasMissing {
		t.Error("expected Completeness finding from stub gate")
	}
}

func TestGateProtocolHandler_CodeGate(t *testing.T) {
	handler := NewGateHandler(newTestSDLCRegistry(t))

	inputJSON := json.RawMessage(`{"files":[{"path":"/nonexistent/file.go","content":"package main\n// TODO: fix this\n"}]}`)
	params, _ := json.Marshal(gateEvalParams{GateName: "static", Input: inputJSON})

	resultJSON, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	var result GateHandlerResult
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	if result.GateName != "code-static" {
		t.Errorf("gate_name = %q, want %q", result.GateName, "code-static")
	}

	if len(result.Findings) == 0 {
		t.Fatal("expected findings from stub gate, got none")
	}

	// Stub always returns a Code Quality finding.
	hasTODO := false
	for _, f := range result.Findings {
		if findingString(f, "category") == "Code Quality" {
			hasTODO = true
		}
	}
	if !hasTODO {
		t.Error("expected Code Quality finding from stub gate")
	}
}

func TestGateProtocolHandler_PlanGate(t *testing.T) {
	handler := NewGateHandler(newTestSDLCRegistry(t))

	inputJSON := json.RawMessage(`{"tasks":[
		{"id":"t1","title":"Task without details","acceptance":""},
		{"id":"t2","title":"Task with details","acceptance":"defined","estimated_hours":4}
	]}`)
	params, _ := json.Marshal(gateEvalParams{GateName: "completeness", Input: inputJSON})

	resultJSON, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	var result GateHandlerResult
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	if result.GateName != "plan-completeness" {
		t.Errorf("gate_name = %q, want %q", result.GateName, "plan-completeness")
	}

	if len(result.Findings) == 0 {
		t.Fatal("expected findings from stub gate, got none")
	}

	// Stub always returns a Task Definition finding.
	hasTaskDef := false
	for _, f := range result.Findings {
		if findingString(f, "category") == "Task Definition" {
			hasTaskDef = true
		}
	}
	if !hasTaskDef {
		t.Error("expected Task Definition finding from stub gate")
	}
}

func TestGateProtocolHandler_DesignCoverageGate(t *testing.T) {
	handler := NewGateHandler(newTestSDLCRegistry(t))

	inputJSON := json.RawMessage(`{"tasks":[
		{"id":"t1","title":"Shared migration foundation","description":"High fan-out task","status":"todo"},
		{"id":"t2","title":"Dependent 1","status":"todo","depends_on":["t1"]},
		{"id":"t3","title":"Dependent 2","status":"todo","depends_on":["t1"]},
		{"id":"t4","title":"Dependent 3","status":"todo","depends_on":["t1"]}
	]}`)
	params, _ := json.Marshal(gateEvalParams{GateName: "design-coverage", Input: inputJSON})

	resultJSON, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	var result GateHandlerResult
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	if result.GateName != "plan-design-coverage" {
		t.Errorf("gate_name = %q, want %q", result.GateName, "plan-design-coverage")
	}

	if len(result.Findings) == 0 {
		t.Fatal("expected findings from stub gate, got none")
	}
}

func TestGateProtocolHandler_UnknownGate(t *testing.T) {
	handler := NewGateHandler(newTestSDLCRegistry(t))

	params, _ := json.Marshal(gateEvalParams{GateName: "nonexistent", Input: json.RawMessage(`{}`)})

	_, err := handler(context.Background(), params)
	if err == nil {
		t.Fatal("expected error for unknown gate, got nil")
	}

	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected *ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "UNKNOWN_GATE" {
		t.Errorf("error code = %q, want %q", pe.Code, "UNKNOWN_GATE")
	}
}

func TestGateProtocolHandler_InvalidParams(t *testing.T) {
	handler := NewGateHandler(newTestSDLCRegistry(t))

	_, err := handler(context.Background(), json.RawMessage(`{invalid json`))
	if err == nil {
		t.Fatal("expected error for invalid JSON params, got nil")
	}

	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected *ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "INVALID_PARAMS" {
		t.Errorf("error code = %q, want %q", pe.Code, "INVALID_PARAMS")
	}
}

func TestGateProtocolHandler_ResultFormat(t *testing.T) {
	// Verify the result has the expected JSON structure fields.
	handler := NewGateHandler(newTestSDLCRegistry(t))

	inputJSON := json.RawMessage(`{"document":{"problem_analysis":"analysis"},"task_id":"task-1"}`)
	params, _ := json.Marshal(gateEvalParams{GateName: "structural", Input: inputJSON})

	resultJSON, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	// Parse as generic map to check field presence.
	var raw map[string]interface{}
	if err := json.Unmarshal(resultJSON, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}

	requiredFields := []string{"gate_name", "findings", "score", "disposition"}
	for _, field := range requiredFields {
		if _, ok := raw[field]; !ok {
			t.Errorf("result missing required field %q", field)
		}
	}

	// Verify findings is an array (even if empty, should be array not null).
	findings, ok := raw["findings"]
	if !ok {
		t.Fatal("missing findings field")
	}
	if _, ok := findings.([]interface{}); !ok {
		t.Errorf("findings should be an array, got %T", findings)
	}

	// Verify disposition is a string.
	disposition, ok := raw["disposition"]
	if !ok {
		t.Fatal("missing disposition field")
	}
	if _, ok := disposition.(string); !ok {
		t.Errorf("disposition should be a string, got %T", disposition)
	}

	// Score should be a number.
	score, ok := raw["score"]
	if !ok {
		t.Fatal("missing score field")
	}
	if _, ok := score.(float64); !ok {
		t.Errorf("score should be a number, got %T", score)
	}
}

func TestGateProtocolHandler_HandlerFuncSignature(t *testing.T) {
	// Verify the handler is compatible with HandlerFunc type.
	fn := NewGateHandler(newTestSDLCRegistry(t))
	_ = fn // compile-time check

	// Also verify it works through EmbeddedTransport.
	transport := NewEmbeddedTransport()
	if err := transport.RegisterHandler("gates", "evaluate", fn); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	inputJSON := json.RawMessage(`{"document":{"problem_analysis":"analysis"}}`)
	paramsJSON, _ := json.Marshal(gateEvalParams{GateName: "structural", Input: inputJSON})

	req := &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    paramsJSON,
		RequestID: "test-1",
	}

	resp, err := transport.Send(context.Background(), req)
	if err != nil {
		t.Fatalf("transport.Send error: %v", err)
	}
	if resp.RequestID != "test-1" {
		t.Errorf("request_id = %q, want %q", resp.RequestID, "test-1")
	}

	var result GateHandlerResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if result.GateName != "StructuralGate" {
		t.Errorf("gate_name = %q, want %q", result.GateName, "StructuralGate")
	}
}
