package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/process"
)

// A copied key set missing passed changes the real router's classification:
// it reaches the retired-envelope detector before noticing the field alias.
func TestGateResponseAliasPrecedesLegacyClassification(t *testing.T) {
	for _, tc := range []struct{ name, raw, rule string }{
		{"alias", `{"Passed":false,"disposition":"NEEDS_REVISION"}`, "field_case"},
		{"canonical_legacy", `{"passed":false,"disposition":"NEEDS_REVISION"}`, "legacy_envelope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := NewPluginManager()
			pm.plugins["provider"] = &ManagedPlugin{
				Discovered: DiscoveredPlugin{Manifest: gateRouterFixtureManifest("provider"), Source: SourceUser},
				Transport:  &rawJSONTransport{raw: json.RawMessage(tc.raw)},
				State:      StateActive, ActiveComps: map[string]bool{"review": true},
			}
			router := NewProcessGateRouter(NewComponentRouter(pm))
			_, err := router.EvaluateGate(context.Background(), &process.GateRouteRequest{GateName: "verification"})
			var protocol *ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != "INVALID_RESULT" || protocol.Details["error_kind"] != "strict_json_upgrade_required" || protocol.Details["rule"] != tc.rule {
				t.Fatalf("want strict classification %s before legacy fallback, got %v", tc.rule, err)
			}
		})
	}
}
