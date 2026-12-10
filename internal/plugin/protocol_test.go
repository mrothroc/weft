package plugin

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestProtocol_RequestMarshal(t *testing.T) {
	req := Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    json.RawMessage(`{}`),
		RequestID: "req_001",
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Request
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Type != TypeRequest {
		t.Errorf("Type = %q, want %q", got.Type, TypeRequest)
	}
	if got.Component != "gates" {
		t.Errorf("Component = %q, want %q", got.Component, "gates")
	}
	if got.Method != "evaluate" {
		t.Errorf("Method = %q, want %q", got.Method, "evaluate")
	}
	if got.RequestID != "req_001" {
		t.Errorf("RequestID = %q, want %q", got.RequestID, "req_001")
	}
}

func TestProtocol_ResponseWithError(t *testing.T) {
	resp := Response{
		Type: TypeResponse,
		Error: &ProtocolError{
			Code:    "NOT_FOUND",
			Message: "task 456 not found",
		},
		RequestID: "req_001",
	}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Response
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Error == nil {
		t.Fatal("expected non-nil error")
	}
	if got.Error.Code != "NOT_FOUND" {
		t.Errorf("Error.Code = %q, want %q", got.Error.Code, "NOT_FOUND")
	}
}

func TestProtocol_ResponseWithResult(t *testing.T) {
	resp := Response{
		Type:      TypeResponse,
		Result:    json.RawMessage(`{"score": 87.5}`),
		RequestID: "req_002",
	}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Response
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Error != nil {
		t.Errorf("expected nil error, got %v", got.Error)
	}
}

func TestProtocol_ProgressRoundTrip(t *testing.T) {
	prog := Progress{
		Type: TypeProgress, Percentage: 50, Message: "Analyzing...", RequestID: "req_001",
	}
	data, err := json.Marshal(prog)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Progress
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Percentage != 50 {
		t.Errorf("Percentage = %d, want 50", got.Percentage)
	}
}

func TestProtocol_InitMessage(t *testing.T) {
	init := InitMessage{
		Type: TypeInit, ProtocolVersion: "1.0",
		Capabilities: map[string]bool{"streaming": true},
	}
	data, err := json.Marshal(init)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got InitMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.ProtocolVersion != "1.0" {
		t.Errorf("ProtocolVersion = %q, want %q", got.ProtocolVersion, "1.0")
	}
}

func TestProtocol_InitResponse(t *testing.T) {
	resp := InitResponse{
		Type: TypeInitResponse, Name: "example-cloud", Version: "1.0.0",
		Components: []string{"gates", "resources"}, ProtocolVersion: "1.0",
	}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got InitResponse
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Name != "example-cloud" {
		t.Errorf("Name = %q, want %q", got.Name, "example-cloud")
	}
	if len(got.Components) != 2 {
		t.Errorf("Components count = %d, want 2", len(got.Components))
	}
}

func TestProtocol_ShutdownMessage(t *testing.T) {
	msg := ShutdownMessage{Type: TypeShutdown}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got ShutdownMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Type != TypeShutdown {
		t.Errorf("Type = %q, want %q", got.Type, TypeShutdown)
	}
}

func TestProtocol_MessageEnvelope(t *testing.T) {
	raw := `{"type": "request", "component": "gates"}`
	var env MessageEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if env.Type != TypeRequest {
		t.Errorf("Type = %q, want %q", env.Type, TypeRequest)
	}
}

func TestProtocol_ProtocolErrorInterface(t *testing.T) {
	pe := &ProtocolError{Code: "NOT_FOUND", Message: "not found"}
	var _ error = pe
	if pe.Error() != "NOT_FOUND: not found" {
		t.Errorf("Error() = %q", pe.Error())
	}
}

func TestWithProtocolErrorTextNilCauseUnwrapsNil(t *testing.T) {
	err := WithProtocolErrorText(nil, "text")
	if got := err.Error(); got != "text" {
		t.Errorf("Error() = %q, want %q", got, "text")
	}
	if cause := errors.Unwrap(err); cause != nil {
		t.Errorf("errors.Unwrap() = %T, want nil", cause)
	}
	var protocolErr *ProtocolError
	if errors.As(err, &protocolErr) {
		t.Error("errors.As(*ProtocolError) = true, want false")
	}
}

func TestWithProtocolErrorTextNilReceiverUnwrapsNil(t *testing.T) {
	var err *protocolErrorText
	if cause := errors.Unwrap(err); cause != nil {
		t.Errorf("errors.Unwrap() = %T, want nil", cause)
	}
}
