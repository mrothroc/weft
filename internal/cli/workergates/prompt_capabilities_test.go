package workergates

import (
	"context"
	"testing"

	coreGate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
)

func promptRouteAdapter(t *testing.T, review bool) *PluginGateRunnerAdapter {
	t.Helper()
	pm := plugin.NewPluginManager()
	definitions := []struct{ name, raw string }{
		{"validator", "name: validator\nversion: 1.0.0\ntransport: stdio\nbinary: fixture\ncomponents:\n  gates:\n    enabled: true\n    handles_gate_types: [inspect]\n    capabilities:\n      - {name: sample:evidence, trust: local}\nbundle:\n  gates:\n    - {name: inspect}\n"},
	}
	if review {
		definitions = append(definitions, struct{ name, raw string }{"reviewer", "name: reviewer\nversion: 1.0.0\ntransport: stdio\nbinary: fixture\ncomponents:\n  review:\n    enabled: true\n    handles_gate_types: [inspect]\n    config:\n      review_kind_by_type: {inspect: [fixture-kind]}\n"})
	}
	for _, d := range definitions {
		m, err := plugin.ParseManifest([]byte(d.raw))
		if err != nil {
			t.Fatal(err)
		}
		component := "gates"
		if d.name == "reviewer" {
			component = "review"
		}
		pm.InsertTestPlugin(d.name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: m, Source: plugin.SourceProject}, State: plugin.StateActive, Transport: &crashTransport{}, ActiveComps: map[string]bool{component: true}})
	}
	return NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm)))
}
func TestGatePromptCapabilitiesSelectedRoute(t *testing.T) {
	for _, review := range []bool{false, true} {
		t.Run(map[bool]string{false: "gates", true: "superseded-validator"}[review], func(t *testing.T) {
			a := promptRouteAdapter(t, review)
			caps, validate, err := a.ObserveGatePromptCapabilities(t.Context(), []string{"inspect"})
			if err != nil || validate == nil {
				t.Fatalf("observe: %v", err)
			}
			if review && len(caps["inspect"]) != 0 {
				t.Fatal("selected-owner support mismatch: superseded validator lent support")
			}
			if !review && (len(caps["inspect"]) != 1 || caps["inspect"][0] != "sample:evidence") {
				t.Fatalf("selected validator declaration missing: %v", caps)
			}
			a.RegisterLocalGate("inspect", nilLocalGateRunner{})
			if err := validate(t.Context()); !plugin.IsDaemonRestartRequired(err) {
				t.Fatalf("changed route: %v", err)
			}
			caps, _, err = a.ObserveGatePromptCapabilities(t.Context(), []string{"inspect"})
			if err != nil || len(caps["inspect"]) != 0 {
				t.Fatal("local override borrowed provider capability")
			}
		})
	}
}

type promptLocalGate struct{ nilLocalGateRunner }

func (promptLocalGate) ObserveGatePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"inspect": {"sample:evidence"}}, func(context.Context) error { return nil }, nil
}
func TestGatePromptCapabilitiesLocalObserver(t *testing.T) {
	a := NewPluginGateRunnerAdapter(nil)
	a.RegisterLocalGate("inspect", promptLocalGate{})
	caps, validate, err := a.ObserveGatePromptCapabilities(t.Context(), []string{"inspect"})
	if err != nil || validate == nil || len(caps["inspect"]) != 1 {
		t.Fatalf("local observation %v: %v", caps, err)
	}
	if err := validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, _ = a.RunGates(t.Context(), []string{"inspect"}, coreGate.StageOutput{})
	a.RegisterLocalGate("inspect", nilLocalGateRunner{})
	if err := validate(t.Context()); !plugin.IsDaemonRestartRequired(err) {
		t.Fatalf("replaced local validator: %v", err)
	}
}
