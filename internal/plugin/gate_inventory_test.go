package plugin

import (
	"strings"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestStaticGateInventorySelection(t *testing.T) {
	makePlugin := func(name, source, component, gate string) DiscoveredPlugin {
		return DiscoveredPlugin{Source: source, Dir: "/plugins/" + name, Manifest: &Manifest{Name: name, Version: "1", Components: NewComponentMap(map[string]*Component{component: {Enabled: true}}), Bundle: &Bundle{Gates: []BundleGate{{Name: gate, Type: "deterministic"}}}}}
	}
	low := makePlugin("low", SourceBundled, "checks", "old")
	high := makePlugin("high", SourceProject, "checks", "new")
	independent := makePlugin("other", SourceUser, "other", "independent")
	for _, tc := range []struct {
		disabled map[string]struct{}
		want     []string
	}{
		{nil, []string{"new", "independent"}},
		{map[string]struct{}{"high": {}}, []string{"old", "independent"}},
	} {
		inv := StaticGateInventory([]DiscoveredPlugin{low, high, independent}, tc.disabled)
		names := map[string]bool{}
		for _, item := range inv {
			if item.Source == "" {
				t.Fatal("missing provenance")
			}
			for _, name := range item.Names {
				names[name] = true
			}
		}
		if len(names) != len(tc.want) {
			t.Fatalf("names=%v", names)
		}
		for _, name := range tc.want {
			if !names[name] {
				t.Fatalf("missing %s: %v", name, names)
			}
		}
	}
}

func TestStaticReviewInventory(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		enabled, disabled, superseded bool
		typed                         []string
		legacy                        any
		want                          bool
	}{
		{name: "typed", enabled: true, typed: []string{"review_check"}, want: true},
		{name: "legacy strings", enabled: true, legacy: []string{"review_check"}, want: true},
		{name: "legacy decoded", enabled: true, legacy: []any{"review_check", 1}, want: true},
		{name: "typed overrides legacy", enabled: true, typed: []string{"other"}, legacy: []string{"review_check"}},
		{name: "disabled component", typed: []string{"review_check"}},
		{name: "disabled plugin", enabled: true, disabled: true, typed: []string{"review_check"}},
		{name: "superseded review but owns other component", enabled: true, superseded: true, typed: []string{"review_check"}},
		{name: "empty review", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dp := DiscoveredPlugin{Source: SourceBundled, Manifest: &Manifest{Name: "provider", Components: NewComponentMap(map[string]*Component{
				"review": {Enabled: tc.enabled, HandlesGateTypes: tc.typed, Config: map[string]any{"types": tc.legacy}},
				"gates":  {Enabled: true, HandlesGateTypes: []string{"not_a_review_gate"}},
			}), Bundle: &Bundle{Gates: []BundleGate{{Name: "bundle_check"}}}}}
			discovered := []DiscoveredPlugin{dp}
			if tc.superseded {
				discovered = append(discovered, DiscoveredPlugin{Source: SourceProject, Manifest: &Manifest{Name: "winner", Components: NewComponentMap(map[string]*Component{"review": {Enabled: true}})}})
			}
			disabled := map[string]struct{}{}
			if tc.disabled {
				disabled["provider"] = struct{}{}
			}
			inv := StaticGateInventory(discovered, disabled)
			def := &process.ProcessDefinition{GateBindings: []process.GateBinding{{Gate: "review_check"}}}
			_, err := process.ValidateGateInventory(def, inv)
			if (err == nil) != tc.want {
				t.Fatalf("inventory=%+v err=%v", inv, err)
			}
			for _, entry := range inv {
				for _, name := range entry.Names {
					if name == "not_a_review_gate" {
						t.Fatal("unrelated component included")
					}
					if name == "review_check" && !strings.Contains(entry.Source, "review component") {
						t.Fatalf("missing provenance: %+v", entry)
					}
				}
			}
			if tc.name == "empty review" && !strings.Contains(err.Error(), "review component") {
				t.Fatalf("empty review lost provenance: %v", err)
			}
		})
	}
}
func TestStaticReviewInventoryWithoutBundle(t *testing.T) {
	dp := DiscoveredPlugin{Source: SourceUser, Manifest: &Manifest{Name: "review-provider", Components: NewComponentMap(map[string]*Component{"review": {Enabled: true, HandlesGateTypes: []string{"review_check"}}})}}
	inv := StaticGateInventory([]DiscoveredPlugin{dp}, nil)
	_, err := process.ValidateGateInventory(&process.ProcessDefinition{GateBindings: []process.GateBinding{{Gate: "review_check"}}}, inv)
	if err != nil {
		t.Fatal(err)
	}
}

func TestStaticReviewInventoryMissingDeclarationField(t *testing.T) {
	dp := DiscoveredPlugin{Source: SourceProject, Manifest: &Manifest{Name: "empty", Components: NewComponentMap(map[string]*Component{"review": {Enabled: true}})}}
	inv := StaticGateInventory([]DiscoveredPlugin{dp}, nil)
	if len(inv) != 1 || !strings.HasSuffix(inv[0].Source, "review component handles_gate_types") || len(inv[0].Names) != 0 {
		t.Fatalf("missing declaration must name handles_gate_types, not an unread legacy field: %+v", inv)
	}
}
