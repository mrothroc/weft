package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// TestIntegration_AllSixVerbsRoundTrip is the headline acceptance test for
// the routing contract. It registers ONE Route that declares every Verb
// (create / list / get / update / delete / action) and confirms each verb
// dispatches end-to-end with the correct Invocation.Action.
//
// This proves the contract covers create/list/get/update/delete/action
// dispatch (acceptance criterion #1).
func TestIntegration_AllSixVerbsRoundTrip(t *testing.T) {
	r := NewRouteRegistry()

	dispatcher := func(_ context.Context, inv Invocation) (json.RawMessage, error) {
		return json.Marshal(map[string]string{"verb": inv.Action})
	}

	err := r.Register(Route{
		Name:        "entity",
		Description: "stub Route exercising every Verb",
		Owner:       "stub-plugin",
		Verbs:       AllVerbs(),
		Dispatcher:  dispatcher,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	cases := []struct {
		action string
		want   string
	}{
		{"create", "create"},
		{"list", "list"},
		{"get", "get"},
		{"update", "update"},
		{"delete", "delete"},
		// VerbAction is the escape hatch; the concrete action name is a
		// plugin-specific string. We exercise it with a non-CRUD label.
		{"claim", "claim"},
	}

	for _, c := range cases {
		t.Run(c.action, func(t *testing.T) {
			params := wireParams(t, "entity", map[string]any{"action": c.action})
			body, err := r.Dispatch(context.Background(), params)
			if err != nil {
				t.Fatalf("Dispatch(%s): %v", c.action, err)
			}
			var got map[string]string
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			if got["verb"] != c.want {
				t.Errorf("dispatch(%s) returned verb=%q, want %q", c.action, got["verb"], c.want)
			}
		})
	}
}

// TestIntegration_NeutralVocabulary_PerVerb confirms the contract types
// themselves carry NO domain vocabulary. Routes can be named with neutral
// labels and the Verb taxonomy alone is sufficient to express the six
// verbs the acceptance criteria require — no task/release/project shape
// leaks into the Route or Invocation.
func TestIntegration_NeutralVocabulary_PerVerb(t *testing.T) {
	// Reflect over Route, Invocation, FlattenedSchema, ParamDef, ParamSet,
	// Registered, and confirm no field name contains a domain term. The
	// canonical "we removed it from core" terms come from the task-shape /
	// release-shape vocabulary; if one slipped into the contract it would
	// be visible here.
	forbidden := []string{"Task", "Release", "Project", "Journey", "Design", "Epic", "Knowledge"} // weft:allow-core-vocab (asserts these domain terms are ABSENT from core contract field names)

	check := func(t *testing.T, typ any) {
		v := reflect.TypeOf(typ)
		if v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		for i := 0; i < v.NumField(); i++ {
			name := v.Field(i).Name
			for _, f := range forbidden {
				if name == f || (len(name) > len(f) && name[:len(f)] == f) {
					t.Errorf("type %s field %q contains forbidden domain term %q",
						v.Name(), name, f)
				}
			}
		}
	}

	check(t, Route{})
	check(t, Invocation{})
	check(t, FlattenedSchema{})
	check(t, ParamDef{})
	check(t, ParamSet{})
	check(t, Registered{})
}

// TestIntegration_RegisteredFlattenedSchema confirms a Route whose Schema is
// the basic three-action fixture exposes its Flattened view via Lookup. This
// is the entry point downstream MCP wiring will use to publish the
// Anthropic-safe schema (see test/e2e/mcp/mcp_contract_test.go).
func TestIntegration_RegisteredFlattenedSchema(t *testing.T) {
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name:       "projects",
		Schema:     fixtureBasicOneOf,
		Dispatcher: echoDispatcher,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	reg, ok := r.Lookup("projects")
	if !ok {
		t.Fatal("Lookup: not found")
	}
	if reg.Flattened == nil {
		t.Fatal("Flattened is nil; Register should have parsed the schema")
	}
	got := append([]string(nil), reg.Flattened.Actions...)
	sort.Strings(got)
	if want := []string{"create", "get", "list"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Flattened.Actions = %v, want %v", got, want)
	}
}

// TestIntegration_DispatchUsingFlattenedActions exercises the full chain: a
// Route registered WITH a schema declares Verbs derived from AllVerbs and
// the dispatch path validates the wire-level action against the verb set
// produced by Flatten. This is what the Domain Registry walking-skeleton
// integration test will exercise in a sibling integration test.
func TestIntegration_DispatchUsingFlattenedActions(t *testing.T) {
	r := NewRouteRegistry()
	calls := 0
	err := r.Register(Route{
		Name:   "entity",
		Schema: fixtureBasicOneOf,
		Verbs:  AllVerbs(),
		Dispatcher: func(_ context.Context, inv Invocation) (json.RawMessage, error) {
			calls++
			return json.Marshal(map[string]any{"action": inv.Action, "n": calls})
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	// The fixture declares three actions: create, get, list. Each must
	// dispatch successfully because the Route declared every Verb.
	for _, action := range []string{"create", "get", "list"} {
		params := wireParams(t, "entity", map[string]any{"action": action})
		if _, err := r.Dispatch(context.Background(), params); err != nil {
			t.Errorf("Dispatch(%s) failed: %v", action, err)
		}
	}
	if calls != 3 {
		t.Errorf("dispatcher called %d times, want 3", calls)
	}
}

// TestIntegration_PrintsDeterministicToolList is a documentation-style test
// that captures the Tools() output for use in downstream composition tests.
// Failures here mean a public type changed shape — update the consumers.
func TestIntegration_PrintsDeterministicToolList(t *testing.T) {
	r := NewRouteRegistry()
	if err := r.Register(Route{Name: "alpha", Owner: "p1", Dispatcher: nopDispatcher}); err != nil {
		t.Fatalf("Register alpha: %v", err)
	}
	if err := r.Register(Route{Name: "beta", Owner: "p2", Dispatcher: nopDispatcher}); err != nil {
		t.Fatalf("Register beta: %v", err)
	}
	got := r.Tools()
	if len(got) != 2 {
		t.Fatalf("Tools() returned %d entries, want 2", len(got))
	}
	summary := fmt.Sprintf("%s(owner=%s),%s(owner=%s)",
		got[0].Route.Name, got[0].Route.Owner,
		got[1].Route.Name, got[1].Route.Owner)
	if want := "alpha(owner=p1),beta(owner=p2)"; summary != want {
		t.Errorf("Tools() summary = %q, want %q", summary, want)
	}
}
