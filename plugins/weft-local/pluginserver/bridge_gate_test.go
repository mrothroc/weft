package pluginserver

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/gate"
)

type reasonOnlyCatalogGate struct{}

func (reasonOnlyCatalogGate) Name() string        { return "fixture" }
func (reasonOnlyCatalogGate) Type() gate.GateType { return gate.Deterministic }
func (reasonOnlyCatalogGate) Check(context.Context, gate.StageOutput) (gate.GateResult, error) {
	return gate.GateResult{Reason: "missing evidence"}, nil
}

func TestCatalogGateReasonResponse(t *testing.T) {
	handler := gatesEvaluateHandler(map[string]gate.Gate{"fixture": reasonOnlyCatalogGate{}})
	raw, err := handler(t.Context(), []byte(`{"gate_name":"fixture","evidence_json":"{}"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"passed":false,"gate_name":"fixture","gate_type":"deterministic","reason":"missing evidence","violations":[]}`; got != want {
		t.Fatalf("catalog verdict = %s, want %s", got, want)
	}
}
