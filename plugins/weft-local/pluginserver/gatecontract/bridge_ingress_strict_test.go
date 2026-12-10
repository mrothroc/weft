package gatecontract_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestToolsIngressStrictClassification(t *testing.T) {
	server := testGatesServer(t)
	response := servertest.StdioRoundtrip(t, server, "tools", "handle", json.RawMessage(`{"Tool":"tasks","arguments":{"action":"list"}}`))
	if response.Error == nil || response.Error.Code != "INVALID_PARAMS" || response.Error.Details["error_kind"] != "strict_json_upgrade_required" || response.Error.Details["rule"] != "field_case" {
		t.Fatalf("serialized strict refusal lost classification: %+v", response.Error)
	}
}

func TestGateIngressStrictClassification(t *testing.T) {
	server := testGatesServer(t)
	response := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(`{"gate_name":"docs_current","evidence_json":"{\"root\":\"a\",\"ROOT\":\"b\"}"}`))
	if response.Error == nil || response.Error.Details["error_kind"] != "strict_json_upgrade_required" || response.Error.Details["rule"] != "fold_duplicate" {
		t.Fatalf("serialized strict evidence refusal: %+v", response.Error)
	}
}
