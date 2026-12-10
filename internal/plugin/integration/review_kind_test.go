package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

func TestReviewKindDeclarationReadback(t *testing.T) {
	profile, err := os.ReadFile(filepath.Join("..", "..", "..", "sdlc-contract", "review-kind-profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, binding, selector, directKind, want string
		declaration                               string
		direct, rawRoute, refuse                  bool
	}{
		{name: "workflow type", binding: "code_review", want: `"change"`},
		{name: "inline alias", binding: "code_review", selector: "code", want: `"change"`},
		{name: "design review", binding: "design_review", want: `"change"`},
		{name: "plan review", binding: "plan_review", want: `"change"`},
		{name: "static", binding: "static"},
		{name: "stochastic acceptance", binding: "acceptance_check"},
		{name: "explicit direct", binding: "code_review", direct: true, directKind: "change", want: `"change"`},
		{name: "raw component", binding: "code_review", direct: true, rawRoute: true, directKind: "change", want: `"change"`},
		{name: "missing direct kind", binding: "code_review", direct: true, refuse: true},
		{name: "missing raw kind", binding: "code_review", direct: true, rawRoute: true, refuse: true},
		{name: "wrong kind", binding: "code_review", direct: true, directKind: "release", refuse: true},
		{name: "kind on static", binding: "static", direct: true, directKind: "change", refuse: true},
		{name: "conflicting selector", binding: "static", selector: "code", refuse: true},
		{name: "unclassified selector", binding: "unknown", refuse: true},
		{name: "missing declaration", binding: "code_review", declaration: `{}`, refuse: true},
		{name: "null list", binding: "code_review", declaration: `{"review_kind_by_type":{"code_review":null}}`, refuse: true},
		{name: "multiple kinds", binding: "code_review", declaration: `{"review_kind_by_type":{"code_review":["one","two"]}}`, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := plugin.NewEmbeddedTransport()
			var calls int
			var captured map[string]json.RawMessage
			if err := transport.RegisterHandler("review", "evaluate", func(_ context.Context, data json.RawMessage) (json.RawMessage, error) {
				calls++
				if err := json.Unmarshal(data, &captured); err != nil {
					return nil, err
				}
				return json.Marshal(map[string]any{"passed": true, "gate_name": tc.binding})
			}); err != nil {
				t.Fatal(err)
			}
			manager := plugin.NewPluginManager()
			t.Cleanup(func() { _ = manager.Close() })
			config := tc.declaration
			if config == "" {
				config = `{"review_kind_by_type":` + string(profile) + `}`
			}
			selected, err := plugin.ParsePackageManifest([]byte(`{
				"name":"selected-fixture","version":"1","transport":"stdio","entry_point":"fixture",
				"components":{"review":{"enabled":true,"handles_gate_types":["static","code_review","design_review","plan_review"],
					"config":` + config + `}}
			}`))
			if err != nil {
				t.Fatal(err)
			}
			losing, err := plugin.ParsePackageManifest([]byte(`{
				"name":"losing-fixture","version":"1","transport":"stdio","entry_point":"fixture",
				"components":{"review":{"enabled":true,"handles_gate_types":["code_review"],
					"config":{"review_kind_by_type":{"code_review":["other-kind"],"unknown":[]}}}}
			}`))
			if err != nil {
				t.Fatal(err)
			}
			manager.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: selected.ToManifest(), Source: plugin.SourceProject}, transport)
			manager.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: losing.ToManifest(), Source: plugin.SourceUser}, plugin.NewEmbeddedTransport())
			router := plugin.NewComponentRouter(manager)
			if tc.direct {
				payload := map[string]any{"project_data": nil}
				if tc.directKind != "" {
					payload["review_kind"] = tc.directKind
				}
				if tc.rawRoute {
					payload["gate_name"] = tc.binding
					payload["type"] = tc.binding
				}
				raw, marshalErr := json.Marshal(payload)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if tc.rawRoute {
					_, err = router.RouteReview(t.Context(), &plugin.Request{Method: "evaluate", Params: raw})
				} else {
					_, err = plugin.EvaluateGateComponent(t.Context(), router, "review", tc.binding, raw)
				}
			} else {
				_, err = plugin.NewProcessGateRouter(router).EvaluateGate(t.Context(), &process.GateRouteRequest{GateName: tc.binding, ReviewType: tc.selector})
			}
			if tc.refuse {
				var protocol *plugin.ProtocolError
				if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" || calls != 0 {
					t.Fatalf("expected a host refusal before transport, got error=%v sends=%d", err, calls)
				}
				return
			}
			if err != nil || calls != 1 || string(captured["review_kind"]) != tc.want {
				t.Fatalf("selected provider scope readback = %s, want %s, sends=%d, error=%v", captured["review_kind"], tc.want, calls, err)
			}
		})
	}
}
