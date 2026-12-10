package transport

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func assertJSONRoundTrip(t *testing.T, original any, target any, fields ...string) {
	t.Helper()

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	for _, field := range fields {
		if !bytes.Contains(data, []byte(field)) {
			t.Fatalf("json.Marshal() = %s, want field %q", data, field)
		}
	}

	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	got := reflect.ValueOf(target).Elem().Interface()
	if !reflect.DeepEqual(got, original) {
		t.Fatalf("round trip mismatch\ngot:  %#v\nwant: %#v", got, original)
	}
}

func TestEnvelopeRoundTrip_InitMessage(t *testing.T) {
	assertJSONRoundTrip(t, InitMessage{
		Type:            TypeInit,
		ProtocolVersion: ProtocolVersion,
		Capabilities: map[string]bool{
			"gates": true,
			"meta":  true,
		},
	}, &InitMessage{}, "type", "protocol_version", "capabilities")
}

func TestEnvelopeRoundTrip_InitResponse(t *testing.T) {
	assertJSONRoundTrip(t, InitResponse{
		Type:            TypeInitResponse,
		Name:            "sample",
		Version:         "v1.2.3",
		Components:      []string{"gates", "storage"},
		ProtocolVersion: ProtocolVersion,
	}, &InitResponse{}, "type", "name", "version", "components", "protocol_version")
}

func TestEnvelopeRoundTrip_Request(t *testing.T) {
	assertJSONRoundTrip(t, Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "check",
		Params:    json.RawMessage(`{"value":true}`),
		RequestID: "req-1",
	}, &Request{}, "type", "component", "method", "params", "request_id")
}

func TestEnvelopeRoundTrip_Response(t *testing.T) {
	assertJSONRoundTrip(t, Response{
		Type:      TypeResponse,
		Result:    json.RawMessage(`{"ok":true}`),
		Error:     &ProtocolError{Code: "WARN", Message: "accepted", Details: map[string]any{"retry": false}},
		RequestID: "req-1",
	}, &Response{}, "type", "result", "error", "request_id")
}

func TestEnvelopeRoundTrip_Progress(t *testing.T) {
	assertJSONRoundTrip(t, Progress{
		Type:       TypeProgress,
		Percentage: 42,
		Message:    "working",
		RequestID:  "req-1",
	}, &Progress{}, "type", "percentage", "message", "request_id")
}

func TestEnvelopeRoundTrip_ShutdownMessage(t *testing.T) {
	assertJSONRoundTrip(t, ShutdownMessage{
		Type: TypeShutdown,
	}, &ShutdownMessage{}, "type")
}

func TestEnvelopeRoundTrip_MessageEnvelope(t *testing.T) {
	assertJSONRoundTrip(t, MessageEnvelope{
		Type: TypeResponse,
	}, &MessageEnvelope{}, "type")
}

func TestEnvelopeRoundTrip_ProtocolError(t *testing.T) {
	assertJSONRoundTrip(t, ProtocolError{
		Code:    "BAD_INPUT",
		Message: "invalid payload",
		Details: map[string]any{
			"field": "value",
			"count": float64(3),
		},
	}, &ProtocolError{}, "code", "message", "details")
}

func TestProtocolErrorError(t *testing.T) {
	err := (&ProtocolError{Code: "FOO", Message: "bar"}).Error()
	if err != "FOO: bar" {
		t.Fatalf("Error() = %q, want %q", err, "FOO: bar")
	}
}

func TestResponseWithResultAndError(t *testing.T) {
	resp := Response{
		Type:      TypeResponse,
		Result:    json.RawMessage(`{"ok":false}`),
		Error:     &ProtocolError{Code: "ERR", Message: "wire allowed"},
		RequestID: "req-1",
	}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	if !bytes.Contains(data, []byte("result")) || !bytes.Contains(data, []byte("error")) {
		t.Fatalf("json.Marshal() = %s, want result and error", data)
	}

	var got Response
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if !reflect.DeepEqual(got, resp) {
		t.Fatalf("round trip mismatch\ngot:  %#v\nwant: %#v", got, resp)
	}
}

func TestProtocolErrorKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *ProtocolError
		want string
	}{
		{"nil", nil, ""}, {"absent", &ProtocolError{}, ""}, {"wrong_type", &ProtocolError{Details: map[string]any{"error_kind": 17}}, ""}, {"kind", &ProtocolError{Details: map[string]any{"error_kind": "malformed_evidence"}}, "malformed_evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, ok := any(tc.err).(interface{ ErrorKind() string })
			if !ok {
				t.Fatal("ProtocolError does not expose structured error_kind")
			}
			if got := kind.ErrorKind(); got != tc.want {
				t.Fatalf("kind=%q want %q", got, tc.want)
			}
		})
	}
}
