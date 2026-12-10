// registry_test.go is the walking-skeleton proof that
// the DomainRegistry can be installed empty (no-op), with one entity.Provider,
// and with a routing.RouteRegistry whose Dispatch round-trips a stub action
// while preserving the *core/plugin.ProtocolError OODA error shape.

package registry

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/routing"
	"wefthq.dev/weft/core/testutil/entitytest"
)

// newStubProvider returns the shared in-memory entity.Provider fake
// (core/testutil/entitytest) configured with the same capability set
// for every kind. The fake implements the full entity.Provider contract;
// these tests exercise only the registry wiring around it.
func newStubProvider(kinds []entity.Kind, caps entity.Capabilities) *entitytest.Provider {
	return entitytest.New(entitytest.Config{Kinds: kinds, Capabilities: caps})
}

// ---------------------------------------------------------------------
// Test A: zero-value / empty registry is a valid no-op.
// ---------------------------------------------------------------------

func TestNew_EmptyIsNoOp(t *testing.T) {
	reg, err := New()
	if err != nil {
		t.Fatalf("New() with no options: %v", err)
	}
	if reg == nil {
		t.Fatal("New() returned nil registry")
	}
	if !reg.IsEmpty() {
		t.Error("IsEmpty() = false on empty registry; want true")
	}
	if got := reg.Providers(); len(got) != 0 {
		t.Errorf("Providers() = %d entries on empty registry; want 0", len(got))
	}
	if got := reg.Kinds(); len(got) != 0 {
		t.Errorf("Kinds() = %v on empty registry; want []", got)
	}
	if reg.Routes() != nil {
		t.Error("Routes() = non-nil on empty registry; want nil")
	}
	if reg.HasRoutes() {
		t.Error("HasRoutes() = true on empty registry; want false")
	}
	if _, ok := reg.ProviderFor("anything"); ok {
		t.Error("ProviderFor() returned ok=true on empty registry")
	}
}

func TestNew_NilReceiverSafe(t *testing.T) {
	var reg *DomainRegistry
	if !reg.IsEmpty() {
		t.Error("nil receiver IsEmpty() should be true")
	}
	if reg.HasRoutes() {
		t.Error("nil receiver HasRoutes() should be false")
	}
	if got := reg.Providers(); got != nil {
		t.Errorf("nil receiver Providers() = %v; want nil", got)
	}
	if got := reg.Kinds(); got != nil {
		t.Errorf("nil receiver Kinds() = %v; want nil", got)
	}
	if reg.Routes() != nil {
		t.Error("nil receiver Routes() should be nil")
	}
	if _, ok := reg.ProviderFor("x"); ok {
		t.Error("nil receiver ProviderFor() should be (nil,false)")
	}
}

// ---------------------------------------------------------------------
// Test B: one stub entity.Provider registers and is looked up by Kind.
// ---------------------------------------------------------------------

func TestNew_WithOneProvider(t *testing.T) {
	kinds := []entity.Kind{"widget"}
	caps := entity.Capabilities{Get: true}
	provider := newStubProvider(kinds, caps)
	reg, err := New(WithProvider(provider))
	if err != nil {
		t.Fatalf("New(WithProvider): %v", err)
	}
	if reg.IsEmpty() {
		t.Error("IsEmpty() = true after WithProvider; want false")
	}
	if got := reg.Kinds(); len(got) != 1 || got[0] != "widget" {
		t.Errorf("Kinds() = %v; want [widget]", got)
	}
	got, ok := reg.ProviderFor("widget")
	if !ok {
		t.Fatal("ProviderFor(widget) = (_,false); want (_,true)")
	}
	if got != provider {
		t.Error("ProviderFor(widget) returned a different Provider instance")
	}
	caps2 := got.Capabilities("widget")
	if !caps2.Get {
		t.Error("Provider.Capabilities(widget).Get = false; want true")
	}
	// Round-trip a Get through the looked-up Provider.
	ref := entity.Ref{Kind: "widget", ID: "w-1"}
	provider.Seed(ref, entity.Record{Data: map[string]any{"label": "alpha"}})
	rec, err := got.Get(context.Background(), entity.GetOp{Ref: ref})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.Data["label"] != "alpha" {
		t.Errorf("Get returned Data[label]=%v; want alpha", rec.Data["label"])
	}
}

func TestNew_WithProvidersSlice(t *testing.T) {
	a := newStubProvider([]entity.Kind{"a-kind"}, entity.Capabilities{List: true})
	b := newStubProvider([]entity.Kind{"b-kind"}, entity.Capabilities{List: true})
	reg, err := New(WithProviders([]entity.Provider{a, b, nil}))
	if err != nil {
		t.Fatalf("New(WithProviders): %v", err)
	}
	kinds := reg.Kinds()
	if len(kinds) != 2 || kinds[0] != "a-kind" || kinds[1] != "b-kind" {
		t.Errorf("Kinds() = %v; want sorted [a-kind b-kind]", kinds)
	}
	if got, ok := reg.ProviderFor("a-kind"); !ok || got != a {
		t.Errorf("ProviderFor(a-kind) = (%v,%v); want (a,true)", got, ok)
	}
	if got, ok := reg.ProviderFor("b-kind"); !ok || got != b {
		t.Errorf("ProviderFor(b-kind) = (%v,%v); want (b,true)", got, ok)
	}
}

// ---------------------------------------------------------------------
// Test C: conflict detection — two providers can't claim the same Kind.
// ---------------------------------------------------------------------

func TestNew_RejectsKindConflict(t *testing.T) {
	a := newStubProvider([]entity.Kind{"shared"}, entity.Capabilities{})
	b := newStubProvider([]entity.Kind{"shared"}, entity.Capabilities{})
	_, err := New(WithProvider(a), WithProvider(b))
	if err == nil {
		t.Fatal("New() with conflicting Kinds should return an error")
	}
	if !strings.Contains(err.Error(), "duplicate EntityKind") {
		t.Errorf("error = %q; want 'duplicate EntityKind' substring", err.Error())
	}
	if !strings.Contains(err.Error(), "shared") {
		t.Errorf("error = %q; want conflicting Kind 'shared' to appear", err.Error())
	}
}

// TestNew_KindConflictErrorNamesAllConflictingIDs locks in the
// conflict-message contract that app_services.go's initServices wrap
// depends on. When multiple Kinds conflict,
// the error message MUST name every offending Kind in a stable,
// quoted, comma-separated form so:
//
//   - operators can grep startup logs for a specific Kind ID, and
//   - the wrapped error initServices returns surfaces the operator-
//     visible diagnostic without requiring source inspection.
func TestNew_KindConflictErrorNamesAllConflictingIDs(t *testing.T) {
	a := newStubProvider([]entity.Kind{"beta", "alpha"}, entity.Capabilities{})
	b := newStubProvider([]entity.Kind{"beta", "alpha"}, entity.Capabilities{})
	_, err := New(WithProvider(a), WithProvider(b))
	if err == nil {
		t.Fatal("New() with two providers claiming Kinds 'alpha' and 'beta' should error")
	}
	msg := err.Error()
	if !strings.Contains(msg, `"alpha"`) {
		t.Errorf("error = %q; want quoted Kind 'alpha' to appear", msg)
	}
	if !strings.Contains(msg, `"beta"`) {
		t.Errorf("error = %q; want quoted Kind 'beta' to appear", msg)
	}
	// Sort order is alphabetical so the message is deterministic across
	// map iteration orders. alpha < beta.
	if !strings.Contains(msg, `"alpha", "beta"`) {
		t.Errorf("error = %q; want deterministic sorted form `\"alpha\", \"beta\"`", msg)
	}
	if !strings.Contains(msg, "duplicate EntityKind") {
		t.Errorf("error = %q; want 'duplicate EntityKind' diagnostic prefix", msg)
	}
}

func TestNew_RejectsProviderWithNoKinds(t *testing.T) {
	empty := newStubProvider(nil, entity.Capabilities{})
	_, err := New(WithProvider(empty))
	if err == nil {
		t.Fatal("New() with provider that has no Kinds should error")
	}
	if !strings.Contains(err.Error(), "no Kinds") {
		t.Errorf("error = %q; want 'no Kinds' substring", err.Error())
	}
}

func TestNew_RejectsEmptyKind(t *testing.T) {
	bad := newStubProvider([]entity.Kind{""}, entity.Capabilities{})
	_, err := New(WithProvider(bad))
	if err == nil {
		t.Fatal("New() with provider declaring empty Kind should error")
	}
	if !strings.Contains(err.Error(), "empty Kind") {
		t.Errorf("error = %q; want 'empty Kind' substring", err.Error())
	}
}

func TestNew_RejectsSelfDuplicateKind(t *testing.T) {
	dup := newStubProvider([]entity.Kind{"x", "x"}, entity.Capabilities{})
	_, err := New(WithProvider(dup))
	if err == nil {
		t.Fatal("New() with provider declaring the same Kind twice should error")
	}
	if !strings.Contains(err.Error(), "duplicate Kind") {
		t.Errorf("error = %q; want 'duplicate Kind' substring", err.Error())
	}
}

func TestNew_SkipsNilProvider(t *testing.T) {
	reg, err := New(WithProvider(nil), WithProvider(nil))
	if err != nil {
		t.Fatalf("New(nil providers): %v", err)
	}
	if !reg.IsEmpty() {
		t.Error("IsEmpty() = false after only-nil providers; want true")
	}
}

// ---------------------------------------------------------------------
// Test D: routing.RouteRegistry installs and Dispatch round-trips, with
// the OODA error shape preserved on the error path.
// ---------------------------------------------------------------------

// echoActionDispatcher returns the verb encoded as JSON. Lets the test
// assert that a registered Route flows through the registry's snapshot
// of *routing.RouteRegistry and reaches the dispatcher unchanged.
func echoActionDispatcher(_ context.Context, inv routing.Invocation) (json.RawMessage, error) {
	type echo struct {
		Tool   string `json:"tool"`
		Action string `json:"action"`
	}
	return json.Marshal(echo{Tool: inv.Tool, Action: inv.Action})
}

func newRoutesWithEcho(t *testing.T) *routing.RouteRegistry {
	t.Helper()
	r := routing.NewRouteRegistry()
	if err := r.Register(routing.Route{
		Name:       "stubtool",
		Owner:      "stub-walking-skeleton",
		Verbs:      []routing.Verb{routing.VerbList, routing.VerbAction},
		Dispatcher: echoActionDispatcher,
	}); err != nil {
		t.Fatalf("routing.Register: %v", err)
	}
	return r
}

func TestNew_WithRoutes_RoundTrip(t *testing.T) {
	routes := newRoutesWithEcho(t)
	reg, err := New(WithRoutes(routes))
	if err != nil {
		t.Fatalf("New(WithRoutes): %v", err)
	}
	if !reg.HasRoutes() {
		t.Fatal("HasRoutes() = false after WithRoutes; want true")
	}
	if reg.Routes() != routes {
		t.Error("Routes() returned a different *RouteRegistry instance")
	}

	env, _ := json.Marshal(map[string]any{
		"tool":      "stubtool",
		"arguments": map[string]any{"action": "list"},
	})
	out, err := reg.Routes().Dispatch(context.Background(), env)
	if err != nil {
		t.Fatalf("Routes().Dispatch: %v", err)
	}
	var got struct {
		Tool   string `json:"tool"`
		Action string `json:"action"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal Dispatch result: %v", err)
	}
	if got.Tool != "stubtool" || got.Action != "list" {
		t.Errorf("Dispatch round-trip = %+v; want tool=stubtool action=list", got)
	}
}

func TestNew_WithRoutes_OODAErrorShapePreserved(t *testing.T) {
	// Unknown tool: registry's RouteRegistry.Dispatch must return a
	// *plugin.ProtocolError with Code=UNKNOWN_TOOL. The DomainRegistry
	// must NOT wrap/translate this error — the OODA contract is a load-
	// bearing invariant of the routing package.
	routes := newRoutesWithEcho(t)
	reg, err := New(WithRoutes(routes))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	env, _ := json.Marshal(map[string]any{
		"tool":      "does-not-exist",
		"arguments": map[string]any{"action": "list"},
	})
	_, err = reg.Routes().Dispatch(context.Background(), env)
	if err == nil {
		t.Fatal("Dispatch on unknown tool should error")
	}
	var pe *plugin.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T; want *plugin.ProtocolError (OODA shape required)", err)
	}
	if pe.Code != routing.CodeUnknownTool {
		t.Errorf("Code = %q; want %q", pe.Code, routing.CodeUnknownTool)
	}
}

// ---------------------------------------------------------------------
// Test E: providers + routes installed together compose without aliasing.
// ---------------------------------------------------------------------

func TestNew_ProvidersAndRoutesCoexist(t *testing.T) {
	provider := newStubProvider([]entity.Kind{"widget"}, entity.Capabilities{Get: true})
	routes := newRoutesWithEcho(t)

	reg, err := New(WithProvider(provider), WithRoutes(routes))
	if err != nil {
		t.Fatalf("New(WithProvider, WithRoutes): %v", err)
	}
	if reg.IsEmpty() {
		t.Error("IsEmpty() = true with both options; want false")
	}
	if _, ok := reg.ProviderFor("widget"); !ok {
		t.Error("ProviderFor(widget) not found after composite construction")
	}
	if !reg.HasRoutes() {
		t.Error("HasRoutes() = false after composite construction")
	}

	// Sanity: dispatching through the installed routes still works.
	env, _ := json.Marshal(map[string]any{
		"tool":      "stubtool",
		"arguments": map[string]any{"action": "list"},
	})
	if _, err := reg.Routes().Dispatch(context.Background(), env); err != nil {
		t.Errorf("Dispatch after composite construction: %v", err)
	}
}
