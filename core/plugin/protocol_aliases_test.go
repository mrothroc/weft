package plugin

import (
	"encoding/json"
	"testing"
)

func TestMessageEnvelope_RoundTrip(t *testing.T) {
	original := MessageEnvelope{Type: "request"}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Verify JSON keys match schema
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	if _, ok := raw["type"]; !ok {
		t.Error("missing JSON key: type")
	}
	// Round-trip
	var decoded MessageEnvelope
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != original {
		t.Errorf("round-trip mismatch: got %+v, want %+v", decoded, original)
	}
}

func TestInitMessage_RoundTrip(t *testing.T) {
	original := InitMessage{
		Type:            TypeInit,
		ProtocolVersion: "1.0",
		Capabilities:    map[string]bool{"gates": true, "resources": false},
	}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	for _, key := range []string{"type", "protocol_version", "capabilities"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("missing JSON key: %s", key)
		}
	}
	var decoded InitMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Type != original.Type {
		t.Errorf("Type: got %q, want %q", decoded.Type, original.Type)
	}
	if decoded.ProtocolVersion != original.ProtocolVersion {
		t.Errorf("ProtocolVersion: got %q, want %q", decoded.ProtocolVersion, original.ProtocolVersion)
	}
	if len(decoded.Capabilities) != len(original.Capabilities) {
		t.Errorf("Capabilities length: got %d, want %d", len(decoded.Capabilities), len(original.Capabilities))
	}
	for k, v := range original.Capabilities {
		if decoded.Capabilities[k] != v {
			t.Errorf("Capabilities[%q]: got %v, want %v", k, decoded.Capabilities[k], v)
		}
	}
}

func TestInitResponse_RoundTrip(t *testing.T) {
	original := InitResponse{
		Type:            TypeInitResponse,
		Name:            "example-cloud",
		Version:         "1.0.0",
		Components:      []string{"gates", "resources"},
		ProtocolVersion: "1.0",
	}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	for _, key := range []string{"type", "name", "version", "components", "protocol_version"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("missing JSON key: %s", key)
		}
	}
	var decoded InitResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Type != original.Type || decoded.Name != original.Name ||
		decoded.Version != original.Version || decoded.ProtocolVersion != original.ProtocolVersion {
		t.Errorf("field mismatch: got %+v, want %+v", decoded, original)
	}
	if len(decoded.Components) != len(original.Components) {
		t.Fatalf("Components length: got %d, want %d", len(decoded.Components), len(original.Components))
	}
	for i, c := range original.Components {
		if decoded.Components[i] != c {
			t.Errorf("Components[%d]: got %q, want %q", i, decoded.Components[i], c)
		}
	}
}

func TestRequest_RoundTrip(t *testing.T) {
	params := json.RawMessage(`{"gate_type":"design"}`)
	original := Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    params,
		RequestID: "req-001",
	}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	for _, key := range []string{"type", "component", "method", "params", "request_id"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("missing JSON key: %s", key)
		}
	}
	var decoded Request
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Type != original.Type || decoded.Component != original.Component ||
		decoded.Method != original.Method || decoded.RequestID != original.RequestID {
		t.Errorf("field mismatch: got %+v, want %+v", decoded, original)
	}
	if string(decoded.Params) != string(original.Params) {
		t.Errorf("Params: got %s, want %s", decoded.Params, original.Params)
	}
}

func TestResponse_RoundTrip(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		result := json.RawMessage(`{"approved":true}`)
		original := Response{
			Type:      TypeResponse,
			Result:    result,
			RequestID: "req-001",
		}
		data, err := json.Marshal(original)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("unmarshal to map: %v", err)
		}
		for _, key := range []string{"type", "result", "request_id"} {
			if _, ok := raw[key]; !ok {
				t.Errorf("missing JSON key: %s", key)
			}
		}
		// error should be omitted on success
		if _, ok := raw["error"]; ok {
			t.Error("error field should be omitted on success")
		}
		var decoded Response
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if string(decoded.Result) != string(original.Result) {
			t.Errorf("Result: got %s, want %s", decoded.Result, original.Result)
		}
	})

	t.Run("error", func(t *testing.T) {
		original := Response{
			Type: TypeResponse,
			Error: &ProtocolError{
				Code:    "NOT_FOUND",
				Message: "gate not found",
				Details: map[string]any{"gate": "design"},
			},
			RequestID: "req-002",
		}
		data, err := json.Marshal(original)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("unmarshal to map: %v", err)
		}
		if _, ok := raw["error"]; !ok {
			t.Error("missing JSON key: error")
		}
		// result should be omitted on error
		if _, ok := raw["result"]; ok {
			t.Error("result field should be omitted on error")
		}
		var decoded Response
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if decoded.Error == nil {
			t.Fatal("Error should not be nil")
		}
		if decoded.Error.Code != original.Error.Code {
			t.Errorf("Error.Code: got %q, want %q", decoded.Error.Code, original.Error.Code)
		}
	})
}

func TestProgress_RoundTrip(t *testing.T) {
	original := Progress{
		Type:       TypeProgress,
		Percentage: 50,
		Message:    "halfway done",
		RequestID:  "req-001",
	}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	for _, key := range []string{"type", "percentage", "message", "request_id"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("missing JSON key: %s", key)
		}
	}
	var decoded Progress
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != original {
		t.Errorf("round-trip mismatch: got %+v, want %+v", decoded, original)
	}
}

func TestShutdownMessage_RoundTrip(t *testing.T) {
	original := ShutdownMessage{Type: TypeShutdown}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	if _, ok := raw["type"]; !ok {
		t.Error("missing JSON key: type")
	}
	var decoded ShutdownMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != original {
		t.Errorf("round-trip mismatch: got %+v, want %+v", decoded, original)
	}
}

func TestProtocolError_ErrorInterface(t *testing.T) {
	pe := &ProtocolError{
		Code:    "INTERNAL",
		Message: "something went wrong",
	}
	var err error = pe
	expected := "INTERNAL: something went wrong"
	if err.Error() != expected {
		t.Errorf("Error(): got %q, want %q", err.Error(), expected)
	}
}

func TestProtocolError_DetailsOmitEmpty(t *testing.T) {
	pe := ProtocolError{Code: "INTERNAL", Message: "fail"}
	data, err := json.Marshal(pe)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	if _, ok := raw["details"]; ok {
		t.Error("details field should be omitted when nil")
	}
}

// TestWireCompatibility_FromCanonicalJSON tests that types can decode JSON
// produced by the existing internal/plugin/protocol.go types. This validates
// wire compatibility by using canonical JSON payloads matching the schema.
func TestWireCompatibility_FromCanonicalJSON(t *testing.T) {
	tests := []struct {
		name    string
		jsonStr string
		decode  func([]byte) error
	}{
		{
			name:    "Request",
			jsonStr: `{"type":"request","component":"gates","method":"evaluate","params":{"gate":"design"},"request_id":"r1"}`,
			decode: func(b []byte) error {
				var r Request
				return json.Unmarshal(b, &r)
			},
		},
		{
			name:    "Response_success",
			jsonStr: `{"type":"response","result":{"ok":true},"request_id":"r1"}`,
			decode: func(b []byte) error {
				var r Response
				return json.Unmarshal(b, &r)
			},
		},
		{
			name:    "Response_error",
			jsonStr: `{"type":"response","error":{"code":"INTERNAL","message":"fail"},"request_id":"r1"}`,
			decode: func(b []byte) error {
				var r Response
				return json.Unmarshal(b, &r)
			},
		},
		{
			name:    "Progress",
			jsonStr: `{"type":"progress","percentage":75,"message":"almost","request_id":"r1"}`,
			decode: func(b []byte) error {
				var p Progress
				return json.Unmarshal(b, &p)
			},
		},
		{
			name:    "InitMessage",
			jsonStr: `{"type":"init","protocol_version":"1.0","capabilities":{"gates":true}}`,
			decode: func(b []byte) error {
				var m InitMessage
				return json.Unmarshal(b, &m)
			},
		},
		{
			name:    "InitResponse",
			jsonStr: `{"type":"init_response","name":"test","version":"1.0.0","components":["gates"],"protocol_version":"1.0"}`,
			decode: func(b []byte) error {
				var r InitResponse
				return json.Unmarshal(b, &r)
			},
		},
		{
			name:    "ShutdownMessage",
			jsonStr: `{"type":"shutdown"}`,
			decode: func(b []byte) error {
				var s ShutdownMessage
				return json.Unmarshal(b, &s)
			},
		},
		{
			name:    "MessageEnvelope",
			jsonStr: `{"type":"request","component":"gates","method":"evaluate","params":{},"request_id":"r1"}`,
			decode: func(b []byte) error {
				var e MessageEnvelope
				return json.Unmarshal(b, &e)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.decode([]byte(tt.jsonStr)); err != nil {
				t.Errorf("failed to decode canonical JSON: %v", err)
			}
		})
	}
}

// TestTypeConstants verifies the string values of type constants match the
// schema enum values.
func TestTypeConstants(t *testing.T) {
	expected := map[string]string{
		"TypeRequest":      "request",
		"TypeResponse":     "response",
		"TypeProgress":     "progress",
		"TypeInit":         "init",
		"TypeInitResponse": "init_response",
		"TypeShutdown":     "shutdown",
	}
	actual := map[string]string{
		"TypeRequest":      TypeRequest,
		"TypeResponse":     TypeResponse,
		"TypeProgress":     TypeProgress,
		"TypeInit":         TypeInit,
		"TypeInitResponse": TypeInitResponse,
		"TypeShutdown":     TypeShutdown,
	}
	for name, want := range expected {
		if got := actual[name]; got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}
