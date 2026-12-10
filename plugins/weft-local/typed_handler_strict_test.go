package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestTypedHandlerStrictClassification(t *testing.T) {
	p, _, _ := handlerAttestationFixture(t, false)
	type request struct {
		Action string `json:"action"`
	}
	registerHandler(p, "tasks", "list", "task", func(context.Context, request) (HandlerResult, error) {
		_, err := pluginreview.DecodeStructuralDesignReceipt(`{"Kind":"design_structural_review"}`)
		return HandlerResult{}, err
	})
	_, err := p.HandleRequest(context.Background(), "tasks", json.RawMessage(`{"action":"list"}`))
	var protocol *ProtocolError
	if !errors.As(err, &protocol) {
		t.Fatalf("untyped error: %v", err)
	}
	raw, err := json.Marshal(protocol)
	if err != nil {
		t.Fatal(err)
	}
	var serialized ProtocolError
	if err := json.Unmarshal(raw, &serialized); err != nil {
		t.Fatal(err)
	}
	if serialized.Code != "INVALID_PARAMS" || serialized.Details["error_kind"] != "strict_json_upgrade_required" || serialized.Details["rule"] != "field_case" {
		t.Fatalf("typed handler discarded strict receipt error: %s", raw)
	}
}
