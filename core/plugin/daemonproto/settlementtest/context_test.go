package settlementtest

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
)

func TestOutsideDecisionContextSetup(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "settlement-only", true: "context-enabled"}[enabled], func(t *testing.T) {
			f := Fixture{OutsideDecisionContext: enabled}
			f.TaskID = "item-fixture"
			f.EscalationID = "decision-fixture"
			f.RepoRoot = "/fixture/project"
			f.Accept = func(context.Context, conformancetest.Acceptance) (daemonproto.DispatchLifecycleReceipt, error) {
				t.Fatal("setup executed acceptance")
				return daemonproto.DispatchLifecycleReceipt{}, nil
			}
			f.BuildAcceptanceRequest = func(context.Context, daemonproto.DispatchLifecycleBinding) (json.RawMessage, error) {
				t.Fatal("setup built acceptance")
				return nil, nil
			}
			reads := 0
			f.Invoke = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				switch method {
				case daemonproto.MethodDispatchSettlementContract:
					return json.Marshal(daemonproto.DispatchSettlementContractResult{Version: 1, Contract: daemonproto.DispatchSettlementContract, ProviderNamespace: "ns-fixture", LifecycleContract: daemonproto.DispatchLifecycleContract, Atomicity: "resolution-and-receipt-v1", Claim: "exclusive-escalation-consumption-v1", Retention: "authority-lifetime", Methods: daemonproto.DispatchSettlementMethods()})
				case daemonproto.MethodDispatchLifecycleContract:
					return json.Marshal(map[string]any{
						"version": 2, "contract": daemonproto.DispatchLifecycleContract, "provider_namespace": "ns-fixture",
						"acceptance": "atomic-enqueue-v1", "session_ownership": "exclusive-reservation-v1", "retention": "authority-lifetime",
						"methods": daemonproto.DispatchLifecycleMethods(), "guarded_dispatch_modes": []string{daemonproto.DispatchModePoll},
					})
				case daemonproto.MethodEscalationListPending:
					return json.Marshal(daemonproto.DispatchSettlementPendingResult{Version: 1, ProviderNamespace: "ns-fixture", RepoRoot: f.RepoRoot, TaskID: f.TaskID, Escalations: []daemonproto.DispatchPendingEscalation{{ID: f.EscalationID, TaskID: f.TaskID, Revision: "decision-version-fixture", Question: "Choose", Options: []string{}, Metadata: map[string]string{}, CreatedAt: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)}}})
				case daemonproto.MethodOutsideDecisionContract:
					return os.ReadFile("../conformancetest/testdata/outside_decision/contract_response.json")
				case daemonproto.MethodOutsideDecisionContext:
					reads++
					raw, err := os.ReadFile("../conformancetest/testdata/outside_decision/context_response.json")
					if err != nil {
						return nil, err
					}
					var result daemonproto.OutsideDecisionContextResult
					if err = json.Unmarshal(raw, &result); err != nil {
						return nil, err
					}
					result.ContextRevision = "read-owned-token-fixture"
					return json.Marshal(result)
				default:
					t.Fatal("unexpected setup method", method)
					return nil, nil
				}
			}
			c := base(t, f)
			want := ""
			if enabled {
				want = "read-owned-token-fixture"
			}
			if c.reserve.Begin.Metadata[daemonproto.OutsideDecisionContextRevision] != want || (reads == 1) != enabled {
				t.Fatal("setup did not obtain its real read token")
			}
		})
	}
}
