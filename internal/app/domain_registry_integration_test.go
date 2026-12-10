// domain_registry_integration_test.go is an integration proof. It
// exercises the neutral registry primitives introduced in an earlier change:
//
//   - A DomainRegistry constructed with one stub entity.Provider lets the
//     runtime look up that Provider by Kind and exercise the contract.
//
//   - A DomainRegistry constructed with a *routing.RouteRegistry
//     round-trips a stub action through Dispatch, and the OODA error
//     shape (*core/plugin.ProtocolError with a stable Code) is preserved
//     on the unknown-tool path.
//
// The stub Provider is the shared neutral fake in
// core/testutil/entitytest, configured here with a Get-only
// capability set so unsupported operations keep returning
// entity.ErrServiceUnavailable.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/entity"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/registry"
	"wefthq.dev/weft/core/routing"
	"wefthq.dev/weft/core/testutil/entitytest"
)

// newIntegrationStubProvider returns the shared in-memory fake advertising
// a single kind with the Get capability only.
func newIntegrationStubProvider(k entity.Kind) *entitytest.Provider {
	return entitytest.New(entitytest.Config{
		Kinds:        []entity.Kind{k},
		Capabilities: entity.Capabilities{Get: true},
	})
}

// TestDomainRegistry_StubProviderRoundTrip is the load-bearing
// integration proof: a registry constructed with one stub
// entity.Provider exposes the Provider through ProviderFor(Kind), and
// the looked-up Provider services a Get call without going through any
// internal/service code path.
func TestDomainRegistry_StubProviderRoundTrip(t *testing.T) {
	provider := newIntegrationStubProvider("widget")
	ref := entity.Ref{Kind: "widget", ID: "w-42"}
	provider.Seed(ref, entity.Record{Data: map[string]any{"label": "round-trip-ok"}})

	reg, err := registry.New(registry.WithProvider(provider))
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}

	got, ok := reg.ProviderFor("widget")
	if !ok {
		t.Fatal("ProviderFor(widget) = (_,false); expected the stub Provider")
	}
	if got != provider {
		t.Fatal("ProviderFor(widget) returned a different Provider instance")
	}
	if !got.Capabilities("widget").Get {
		t.Fatal("Capabilities(widget).Get = false; stub must advertise Get")
	}

	rec, err := got.Get(context.Background(), entity.GetOp{Ref: ref})
	if err != nil {
		t.Fatalf("Get(ref) through DomainRegistry-looked-up Provider: %v", err)
	}
	if rec.Data["label"] != "round-trip-ok" {
		t.Errorf("Get returned Data[label]=%v; want round-trip-ok", rec.Data["label"])
	}
}

// TestDomainRegistry_RoutingDispatchRoundTrip verifies that a registry
// constructed with a routing.RouteRegistry round-trips a stub action via
// Routes().Dispatch.
func TestDomainRegistry_RoutingDispatchRoundTrip(t *testing.T) {
	routes := routing.NewRouteRegistry()
	if err := routes.Register(routing.Route{
		Name:  "stubtool",
		Owner: "integration-stub",
		Verbs: []routing.Verb{routing.VerbList, routing.VerbAction},
		Dispatcher: func(_ context.Context, inv routing.Invocation) (json.RawMessage, error) {
			return json.Marshal(map[string]string{
				"tool":   inv.Tool,
				"action": inv.Action,
			})
		},
	}); err != nil {
		t.Fatalf("routing.Register: %v", err)
	}

	reg, err := registry.New(registry.WithRoutes(routes))
	if err != nil {
		t.Fatalf("registry.New(WithRoutes): %v", err)
	}
	if !reg.HasRoutes() {
		t.Fatal("HasRoutes() = false after WithRoutes")
	}

	env, _ := json.Marshal(map[string]any{
		"tool":      "stubtool",
		"arguments": map[string]any{"action": "list"},
	})
	out, err := reg.Routes().Dispatch(context.Background(), env)
	if err != nil {
		t.Fatalf("Routes().Dispatch: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal Dispatch result: %v", err)
	}
	if got["tool"] != "stubtool" || got["action"] != "list" {
		t.Errorf("Dispatch round-trip = %+v; want tool=stubtool action=list", got)
	}

	// OODA error shape preserved: an unknown tool surfaces as
	// *plugin.ProtocolError with Code=UNKNOWN_TOOL.
	badEnv, _ := json.Marshal(map[string]any{
		"tool":      "does-not-exist",
		"arguments": map[string]any{"action": "list"},
	})
	_, err = reg.Routes().Dispatch(context.Background(), badEnv)
	if err == nil {
		t.Fatal("Dispatch on unknown tool should error")
	}
	var pe *coreplugin.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T; want *plugin.ProtocolError (OODA shape required)", err)
	}
	if pe.Code != routing.CodeUnknownTool {
		t.Errorf("Code = %q; want %q", pe.Code, routing.CodeUnknownTool)
	}
}

// TestDomainRegistry_ProviderAndRoutesComposable verifies that the neutral
// registry can compose entity providers and action routes independently of
// the app composition root.
func TestDomainRegistry_ProviderAndRoutesComposable(t *testing.T) {
	provider := newIntegrationStubProvider("widget")
	routes := routing.NewRouteRegistry()
	composed, err := registry.New(
		registry.WithProvider(provider),
		registry.WithRoutes(routes),
	)
	if err != nil {
		t.Fatalf("registry.New(populated): %v", err)
	}
	if composed.IsEmpty() {
		t.Fatal("populated registry IsEmpty() = true; want false")
	}
	if _, ok := composed.ProviderFor("widget"); !ok {
		t.Fatal("ProviderFor(widget) = (_,false) on populated registry")
	}
	if composed.Routes() != routes {
		t.Fatal("Routes() did not return the registered *RouteRegistry")
	}
}
