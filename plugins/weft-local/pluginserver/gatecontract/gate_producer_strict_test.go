package gatecontract_test

import (
	"encoding/json"
	"strings"
	"testing"

	hostplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestRealBundledGateResponseStrictDecode(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(map[bool]string{false: "deny", true: "allow"}[allowed], func(t *testing.T) {
			server := testGatesServer(t)
			evidence := `{}`
			if allowed {
				fields := map[string]string{}
				for _, key := range []string{"problem_analysis", "proposed_solution", "implementation_plan", "technical_decisions", "testing_strategy", "risk_assessment"} {
					fields[key] = "This section contains sufficient concrete implementation detail for the structural prerequisite"
				}
				raw, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				evidence = string(raw)
			}
			params, err := json.Marshal(map[string]string{"gate_name": "plan_structure", "evidence_json": evidence})
			if err != nil {
				t.Fatal(err)
			}
			resp := servertest.StdioRoundtrip(t, server, "gates", "evaluate", params)
			servertest.AssertNoProtocolError(t, resp)
			if !strings.Contains(string(resp.Result), `"gate_type"`) {
				t.Fatal("not the real complete catalog envelope")
			}
			r, err := hostplugin.DecodeGateResult("plan_structure", "gates", resp.Result)
			if err != nil {
				t.Fatal(err)
			}
			if r.Passed != allowed {
				t.Fatalf("passed=%v want %v", r.Passed, allowed)
			}
			raw := append(append([]byte{}, resp.Result[:len(resp.Result)-1]...), []byte(`,"PASSED":true}`)...)
			if _, err := hostplugin.DecodeGateResult("plan_structure", "gates", raw); err == nil {
				t.Fatal("override accepted")
			}
		})
	}
}
