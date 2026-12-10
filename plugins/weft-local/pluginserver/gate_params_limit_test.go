package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

// padParams keeps the JSON valid and only grows its byte size.
func padParams(base string, size int) json.RawMessage {
	return json.RawMessage(base + strings.Repeat(" ", size-len(base)))
}

func sizeRefused(err error) bool {
	var refused *jsonstrict.Error
	return errors.As(err, &refused) && refused.Rule == "size"
}

// Gate params arrive in a stdio frame of up to DefaultMaxFrameBytes, and the
// evidence inside them is decoded under OpenMaxBytes. The envelope decode must
// not refuse what the frame admitted.
func TestGateEvaluateParamsDecodeUpToFrameLimit(t *testing.T) {
	t.Parallel()
	_, err := evaluateGate(context.Background(), map[string]gate.Gate{}, padParams(`{"gate_name":"missing","evidence_json":"{}"}`, 5<<20))
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Details["error_kind"] != "gate_not_found" {
		t.Fatalf("params within the frame limit were not decoded: %v", err)
	}
	_, err = evaluateGate(context.Background(), map[string]gate.Gate{}, padParams(`{"gate_name":"missing","evidence_json":"{}"}`, transport.DefaultMaxFrameBytes+1))
	if !errors.As(err, &pe) || !strings.Contains(pe.Message, "parse gates.evaluate params") {
		t.Fatalf("params over the frame limit were not refused at decode: %v", err)
	}
}

func TestWorkflowTransitionParamsDecodeUpToFrameLimit(t *testing.T) {
	t.Parallel()
	base := `{"workflow_name":"missing","workflow_yaml":"","from":"a","to":"b","evidence_json":"{}"}`
	_, err := runWorkflowTransition(context.Background(), map[string]gate.Gate{}, padParams(base, 5<<20))
	if err == nil || sizeRefused(err) || strings.Contains(err.Error(), "parse workflows.transition params") {
		t.Fatalf("params within the frame limit were not decoded: %v", err)
	}
	_, err = runWorkflowTransition(context.Background(), map[string]gate.Gate{}, padParams(base, transport.DefaultMaxFrameBytes+1))
	if !sizeRefused(err) {
		t.Fatalf("params over the frame limit were not refused at decode: %v", err)
	}
}
