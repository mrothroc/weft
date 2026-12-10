package transport

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// This interface lets the behavioral red run compile before the implementation.
type errorEvidence interface {
	CaptureResponseErrorWire([]byte, string)
	CopyValidatedErrorEvidence(*ProtocolError, func([]byte, string) bool)
	HasValidatedErrorEvidence() bool
}

func evidenceFor(t *testing.T, e *ProtocolError) errorEvidence {
	t.Helper()
	v, ok := any(e).(errorEvidence)
	if !ok {
		t.Fatal("canonical error does not preserve original-response evidence")
	}
	return v
}

func TestProtocolErrorEvidence(t *testing.T) {
	raw := []byte(`{"type":"response","request_id":"request-a","error":{"code":"CONFLICT","message":"private-message","details":{"kind":"refused","count":1}}}`)
	var response Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	source := evidenceFor(t, response.Error)
	if source.HasValidatedErrorEvidence() {
		t.Fatal("map-only error has evidence")
	}
	source.CaptureResponseErrorWire(raw, "request-a")
	response.Error.Message = "safe source"
	for _, value := range []any{response.Error, *response.Error} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			output := fmt.Sprintf(format, value)
			if strings.Contains(output, "private-message") || strings.Contains(output, "request-a") {
				t.Fatal("captured original escaped diagnostic formatting")
			}
		}
	}
	// Capture must own its bytes; the caller's frame buffer may be reused.
	raw[0] = ' '
	copy := &ProtocolError{Code: "CONFLICT", Message: "safe message", Details: map[string]any{"kind": "refused", "count": float64(1)}}
	calls := 0
	source.CopyValidatedErrorEvidence(copy, func(original []byte, id string) bool {
		calls++
		return original[0] == '{' && id == "request-a"
	})
	if calls != 1 || !evidenceFor(t, copy).HasValidatedErrorEvidence() {
		t.Fatal("validated original evidence did not survive safe message-only copy")
	}
	for _, output := range []string{fmt.Sprintf("%#v", copy), string(mustEvidenceJSON(t, copy))} {
		if strings.Contains(output, "private-message") || strings.Contains(output, "request-a") {
			t.Fatal("private wire evidence escaped formatting")
		}
	}
	copy.Details["kind"] = "changed"
	if evidenceFor(t, copy).HasValidatedErrorEvidence() {
		t.Fatal("mutated authority retained evidence")
	}
}

func TestProtocolErrorEvidenceRefusesChangedOrMissingOriginal(t *testing.T) {
	frame := `{"type":"response","request_id":"request-a","error":{"code":"CONFLICT","message":"message","details":{"kind":"refused"}}}`
	for _, scenario := range []string{"no capture", "validator refuses", "wrong delivery", "changed source", "changed copy", "numeric rounding", "oversized"} {
		t.Run(scenario, func(t *testing.T) {
			raw := []byte(frame)
			if scenario == "numeric rounding" {
				raw = []byte(strings.Replace(frame, `"kind":"refused"`, `"count":9007199254740993`, 1))
			}
			var response Response
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			source := evidenceFor(t, response.Error)
			id := "request-a"
			if scenario == "wrong delivery" {
				id = "request-b"
			}
			if scenario == "oversized" {
				raw = append(raw, []byte(strings.Repeat(" ", DefaultMaxFrameBytes))...)
			}
			if scenario != "no capture" {
				source.CaptureResponseErrorWire(raw, id)
			}
			copy := &ProtocolError{Code: response.Error.Code, Message: "safe", Details: response.Error.Details}
			if scenario == "changed source" {
				response.Error.Code = "NOT_FOUND"
			}
			if scenario == "changed copy" {
				copy.Code = "NOT_FOUND"
			}
			source.CopyValidatedErrorEvidence(copy, func([]byte, string) bool { return scenario != "validator refuses" })
			if evidenceFor(t, copy).HasValidatedErrorEvidence() {
				t.Fatal("unproven or changed authority acquired evidence")
			}
		})
	}
}

func TestProtocolErrorEvidenceCopyAndConsumption(t *testing.T) {
	raw := []byte(`{"type":"response","request_id":"r","error":{"code":"CONFLICT","message":"m","details":{"kind":"refused"}}}`)
	original := &ProtocolError{Code: "CONFLICT", Message: "m", Details: map[string]any{"kind": "refused"}}
	first := &ProtocolError{Code: original.Code, Message: "safe", Details: original.Details}
	source := evidenceFor(t, original)
	source.CaptureResponseErrorWire(raw, "r")
	source.CopyValidatedErrorEvidence(first, func([]byte, string) bool { return true })
	second := &ProtocolError{Code: first.Code, Message: "safe again", Details: first.Details}
	evidenceFor(t, first).CopyValidatedErrorEvidence(second, nil)
	if !evidenceFor(t, second).HasValidatedErrorEvidence() {
		t.Fatal("verified copy lost evidence")
	}
	// Successful or failed sanitation consumes raw capture, never retries it.
	for _, accepted := range []bool{false, true} {
		source.CaptureResponseErrorWire(raw, "r")
		source.CopyValidatedErrorEvidence(first, func([]byte, string) bool { return accepted })
		calls := 0
		source.CopyValidatedErrorEvidence(second, func([]byte, string) bool { calls++; return true })
		if calls != 0 || evidenceFor(t, second).HasValidatedErrorEvidence() {
			t.Fatal("raw capture survived sanitation")
		}
	}
}

func TestProtocolErrorPluginOriginMarker(t *testing.T) {
	host := &ProtocolError{Code: "TIMEOUT", Message: "request timed out"}
	if host.ReceivedFromPlugin() {
		t.Fatal("fresh error claimed plugin origin")
	}
	host.MarkReceivedFromPlugin()
	if !host.ReceivedFromPlugin() {
		t.Fatal("marker not set")
	}
	var nilError *ProtocolError
	if nilError.ReceivedFromPlugin() {
		t.Fatal("nil error claimed plugin origin")
	}
	nilError.MarkReceivedFromPlugin() // must not panic
}

func TestCopyValidatedErrorEvidencePreservesPluginOrigin(t *testing.T) {
	// A real provider upload error omits the optional details object, so the
	// strict validator cannot confer authority; provenance must still survive.
	raw := []byte(`{"type":"response","request_id":"request-a","error":{"code":"workspace_too_large","message":"private"}}`)
	var response Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	source := response.Error
	source.MarkReceivedFromPlugin()
	source.CaptureResponseErrorWire(raw, "request-a")
	copy := &ProtocolError{Code: source.Code, Message: "safe"}
	source.CopyValidatedErrorEvidence(copy, func([]byte, string) bool { return false })
	if !copy.ReceivedFromPlugin() {
		t.Fatal("safe copy lost plugin provenance")
	}
	if copy.HasValidatedErrorEvidence() {
		t.Fatal("unvalidated error gained authority")
	}
}

func mustEvidenceJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
