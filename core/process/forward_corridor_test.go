package process

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestForwardCorridor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, tc := range []struct {
		name, entry, end string
		edges            map[string][]string
		reason           ForwardCorridorReason
		path             []string
	}{
		{name: "linear", entry: "alpha", end: "gamma", edges: map[string][]string{"alpha": {"beta"}, "beta": {"gamma"}}, path: []string{"alpha", "beta", "gamma"}},
		{name: "revision loop inside corridor", entry: "alpha", end: "omega", edges: map[string][]string{"alpha": {"beta"}, "beta": {"alpha", "gamma"}, "gamma": {"omega"}}, path: []string{"alpha", "beta", "gamma", "omega"}},
		{name: "cycle alone is not a back edge", entry: "beta", end: "omega", edges: map[string][]string{"alpha": {"beta", "gamma"}, "beta": {"gamma"}, "gamma": {"beta", "omega"}}, reason: ForwardCorridorAmbiguous},
		{name: "parallel paths", entry: "alpha", end: "omega", edges: map[string][]string{"alpha": {"beta", "gamma"}, "beta": {"omega"}, "gamma": {"omega"}}, reason: ForwardCorridorAmbiguous},
		{name: "parallel paths reordered", entry: "alpha", end: "omega", edges: map[string][]string{"alpha": {"gamma", "beta"}, "beta": {"omega"}, "gamma": {"omega"}}, reason: ForwardCorridorAmbiguous},
		{name: "inverted", entry: "gamma", end: "alpha", edges: map[string][]string{"alpha": {"beta"}, "beta": {"gamma"}}, reason: ForwardCorridorInverted},
		{name: "unreachable end", entry: "alpha", end: "omega", edges: map[string][]string{"alpha": {"beta"}}, reason: ForwardCorridorNotContiguous},
		{name: "unreachable entry is not an extra initial", entry: "omega", end: "gamma", edges: map[string][]string{"alpha": {"gamma"}, "omega": {"gamma"}}, reason: ForwardCorridorNotContiguous},
		{name: "unreachable predecessor does not affect dominance", entry: "alpha", end: "gamma", edges: map[string][]string{"alpha": {"beta"}, "beta": {"alpha", "gamma"}, "omega": {"beta"}}, path: []string{"alpha", "beta", "gamma"}},
		{name: "reachable self loop", entry: "alpha", end: "gamma", edges: map[string][]string{"alpha": {"alpha", "gamma"}}, path: []string{"alpha", "gamma"}},
		{name: "duplicate edge is one path", entry: "alpha", end: "gamma", edges: map[string][]string{"alpha": {"beta", "beta"}, "beta": {"gamma"}}, path: []string{"alpha", "beta", "gamma"}},
		{name: "unknown endpoint", entry: "alias", end: "gamma", edges: map[string][]string{"alpha": {"gamma"}}, reason: ForwardCorridorEndpointUnknown},
		{name: "same endpoint", entry: "alpha", end: "alpha", edges: map[string][]string{"alpha": {"gamma"}}, reason: ForwardCorridorSameEndpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := &ProcessDefinition{Initial: "alpha", States: map[string]State{}, Transitions: tc.edges, Universal: []string{"omega"}}
			for _, name := range []string{"alpha", "beta", "gamma", "omega"} {
				def.States[name] = State{Name: name, ExecutorAction: "transform"}
			}
			path, err := ForwardCorridor(def, tc.entry, tc.end)
			if tc.reason != "" {
				var refusal *ForwardCorridorError
				if !errors.As(err, &refusal) || refusal.Reason != tc.reason || refusal.Entry != tc.entry || refusal.End != tc.end {
					t.Fatalf("got %v; want %s for %s..%s", err, tc.reason, tc.entry, tc.end)
				}
				if path != nil {
					t.Fatalf("refusal returned partial path: %v", path)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(path, tc.path) {
				t.Fatalf("path=%v; want %v", path, tc.path)
			}
		})
	}
}

func TestForwardCorridorExcludesDeclaredClaimReturnEdge(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	base := func(claimTarget string) *ProcessDefinition {
		return &ProcessDefinition{
			Initial: "todo",
			States: map[string]State{
				"todo":    {Name: "todo", Claimable: true, ClaimTarget: "claimed"},
				"claimed": {Name: "claimed"},
				"design":  {Name: "design", Claimable: true, ClaimTarget: claimTarget, ExecutorAction: "design"},
				"review":  {Name: "review", ExecutorAction: "design_review"},
			},
			Transitions: map[string][]string{
				"todo":    {"claimed", "design"},
				"claimed": {"design"},
				"design":  {"claimed", "review"},
			},
		}
	}
	t.Run("claim return edge is a loop", func(t *testing.T) {
		path, err := ForwardCorridor(base("claimed"), "design", "review")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(path, []string{"design", "review"}) {
			t.Fatalf("path=%v; want [design review]", path)
		}
	})
	t.Run("undeclared return edge stays ambiguous", func(t *testing.T) {
		_, err := ForwardCorridor(base("other"), "design", "review")
		var refusal *ForwardCorridorError
		if !errors.As(err, &refusal) || refusal.Reason != ForwardCorridorAmbiguous {
			t.Fatalf("got %v; want ambiguous", err)
		}
	})
}

func TestForwardCorridorDefinitionRequired(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, def := range []*ProcessDefinition{nil, {Initial: "absent", States: map[string]State{"alpha": {}, "omega": {}}, Transitions: map[string][]string{"absent": {"alpha"}, "alpha": {"omega"}}}} {
		_, err := ForwardCorridor(def, "alpha", "omega")
		var refusal *ForwardCorridorError
		if !errors.As(err, &refusal) || refusal.Reason != ForwardCorridorInvalidDefinition {
			t.Fatalf("got %v; want invalid definition", err)
		}
	}
}

func TestForwardCorridorIsPureAndIgnoresExecutionMetadata(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	def := &ProcessDefinition{Initial: "alpha", States: map[string]State{"alpha": {}, "beta": {Terminal: true, EscalationHandler: "notify"}, "omega": {}}, Transitions: map[string][]string{"alpha": {"beta"}, "beta": {"omega"}}}
	before, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	path, err := ForwardCorridor(def, "alpha", "omega")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(path, []string{"alpha", "beta", "omega"}) {
		t.Fatalf("execution metadata changed graph selection: %v", path)
	}
	path[1] = "caller-mutated"
	after, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("corridor selection or returned slice mutated definition")
	}
}
