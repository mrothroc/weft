package service

import "testing"

const gatedProcessYAML = `process:
  name: gated-copy
  version: "1.0"
states:
  - name: open
  - name: done
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: open
transitions:
  - from: open
    to: [done]
universal_transitions: []
gate_bindings:
  - transition: {from: open, to: done}
    gate: review
    auto: true
    value: true
preconditions: []
gates:
  review:
    deterministic: [static]
    stochastic:
      - endpoint: reviewer
        regime: strict
    dimensions:
      quality: 1.0
    threshold: 0.70
`

// TestValidatedProcessDefinition_DefinitionCopySharesNoGateSlices pins that a
// caller mutating the gate lists of a DefinitionCopy cannot reach the carrier.
// GateConfig is a struct held by value in the Gates map, but its Deterministic
// and Stochastic fields are slices, so a copy that only clones the map would
// still share their backing arrays.
func TestValidatedProcessDefinition_DefinitionCopySharesNoGateSlices(t *testing.T) {
	carrier, err := ParseValidatedProcess([]byte(gatedProcessYAML), "gated-copy")
	if err != nil {
		t.Fatalf("ParseValidatedProcess: %v", err)
	}

	mutable := carrier.DefinitionCopy()
	options := mutable.GateBindings[0].Options
	if len(options) == 0 {
		t.Fatal("no options")
	}
	options[0] = '!'
	if carrier.DefinitionCopy().GateBindings[0].Options[0] != '{' {
		t.Fatal("shared options")
	}
	mutable.Gates["review"].Deterministic[0] = "poisoned-deterministic"
	mutable.Gates["review"].Stochastic[0].Endpoint = "poisoned-endpoint"
	mutable.Gates["review"].Dimensions["quality"] = 0

	fresh := carrier.DefinitionCopy().Gates["review"]
	if got := fresh.Deterministic[0]; got != "static" {
		t.Errorf("carrier Deterministic[0] = %q after mutating a copy, want %q", got, "static")
	}
	if got := fresh.Stochastic[0].Endpoint; got != "reviewer" {
		t.Errorf("carrier Stochastic[0].Endpoint = %q after mutating a copy, want %q", got, "reviewer")
	}
	if got := fresh.Dimensions["quality"]; got != 1.0 {
		t.Errorf("carrier Dimensions[quality] = %v after mutating a copy, want 1.0", got)
	}
}

// TestValidatedProcessDefinition_ZeroValueIsEmpty pins that a zero-value
// carrier, which any package can write, answers with zero values instead of
// dereferencing a nil definition.
func TestValidatedProcessDefinition_ZeroValueIsEmpty(t *testing.T) {
	zero := &ValidatedProcessDefinition{}
	if !zero.Empty() {
		t.Fatal("zero-value carrier is not Empty")
	}
	if zero.Name() != "" || zero.Initial() != "" || zero.DefinitionCopy() != nil || zero.States() != nil {
		t.Fatal("zero-value carrier returned a non-zero answer")
	}
	if _, ok := zero.State("open"); ok {
		t.Fatal("zero-value carrier reported a state")
	}
}
