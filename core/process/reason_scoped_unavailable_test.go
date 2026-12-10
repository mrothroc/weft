package process

import (
	"slices"
	"testing"
	"wefthq.dev/weft/core/gate"
)

func TestReasonScopedUnavailableBinding(t *testing.T) {
	def, err := ParseProcessYAML([]byte("process: {name: test}\ninitial: start\nstates:\n - name: start\ngate_bindings:\n - transition: {from: start, to: end}\n   gate: check\n   on_unavailable: allow_if_unresolved\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.GateBindings[0].UnavailablePolicy() != gate.OnUnavailableAllowIfUnresolved {
		t.Fatal(def.GateBindings)
	}
	values := AcceptedOnUnavailable()
	if !slices.Contains(values, gate.OnUnavailableAllowIfUnresolved) {
		t.Fatal(values)
	}
	values[0] = "mutated"
	if slices.Contains(AcceptedOnUnavailable(), "mutated") {
		t.Fatal("shared slice")
	}
}
