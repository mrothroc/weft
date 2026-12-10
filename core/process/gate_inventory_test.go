package process

import (
	"strings"
	"testing"
)

func TestGateInventoryMembership(t *testing.T) {
	inv := []GateInventory{{Source: "sample@1 (manifest)", Names: []string{"check"}}}
	for _, tc := range []struct {
		name, reason string
		inventory    []GateInventory
		wantErr      bool
	}{
		{"check", "", inv, false}, {"typo", "", inv, true}, {"check", "", nil, true},
		{"missing", "deployment provider", inv, false}, {"check", "deployment provider", inv, false},
	} {
		def := &ProcessDefinition{GateBindings: []GateBinding{{From: "a", To: "b", Gate: tc.name, AllowUnresolved: tc.reason}}}
		warnings, err := ValidateGateInventory(def, tc.inventory)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%+v: %v", tc, err)
		}
		if tc.reason != "" && tc.name != "check" && (len(warnings) != 1 || !strings.Contains(warnings[0], "gate resolution was not verified")) {
			t.Fatalf("warnings: %v", warnings)
		}
		if tc.name == "check" && len(warnings) != 0 {
			t.Fatalf("declared gate produced warnings: %v", warnings)
		}
		if err != nil && !strings.Contains(err.Error(), "inventory") {
			t.Fatal(err)
		}
	}
}

func TestAllowUnresolvedRequiresReason(t *testing.T) {
	base := string(genericProviderWorkflow(t))
	base = strings.Replace(base, "gate_bindings: []", "gate_bindings:\n  - transition: {from: queued, to: running}\n    gate: check\n    allow_unresolved: VALUE", 1)
	for _, value := range []string{`""`, `"  "`, "null", "true", "12", "[]", "{}"} {
		if _, err := ParseProcessYAML([]byte(strings.Replace(base, "VALUE", value, 1))); err == nil {
			t.Errorf("accepted %s", value)
		}
	}
}

func TestGateInventoryDiagnosticListsAvailableNames(t *testing.T) {
	def := &ProcessDefinition{GateBindings: []GateBinding{{From: "a", To: "b", Gate: "typo"}}}
	for _, source := range []string{"sample@1 (manifest)", ""} {
		_, err := ValidateGateInventory(def, []GateInventory{{Source: source, Names: []string{"zeta", "alpha", "zeta", ""}}})
		if err == nil || !strings.Contains(err.Error(), "available gates: alpha, zeta") {
			t.Fatalf("source %q: %v", source, err)
		}
		if strings.Contains(err.Error(), "inventory: empty") || strings.Contains(err.Error(), ": ;") {
			t.Fatalf("misleading inventory: %v", err)
		}
	}
}

func TestGateInventoryNilDefinition(t *testing.T) {
	if _, err := ValidateGateInventory(nil, nil); err == nil {
		t.Fatal("nil definition accepted")
	}
}

func TestGateInventoryEmptyDeclarations(t *testing.T) {
	def := &ProcessDefinition{GateBindings: []GateBinding{{From: "a", To: "b", Gate: "missing"}}}
	_, err := ValidateGateInventory(def, []GateInventory{{Source: "sample@1"}})
	if err == nil || !strings.Contains(err.Error(), "available gates: (none)") {
		t.Fatalf("missing empty inventory label: %v", err)
	}
}

func TestAllowUnresolvedTrimsReason(t *testing.T) {
	base := strings.Replace(string(genericProviderWorkflow(t)), "gate_bindings: []", "gate_bindings:\n  - transition: {from: queued, to: running}\n    gate: check\n    allow_unresolved: \"  deployment provider  \"", 1)
	def, err := ParseProcessYAML([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if got := def.GateBindings[0].AllowUnresolved; got != "deployment provider" {
		t.Fatalf("reason = %q", got)
	}
}

func TestGateInventoryDiagnosticPreservesNameProvenance(t *testing.T) {
	def := &ProcessDefinition{GateBindings: []GateBinding{{Gate: "typo"}}}
	_, err := ValidateGateInventory(def, []GateInventory{
		{Source: "provider-a bundle", Names: []string{"alpha"}},
		{Source: "provider-b component", Names: []string{"beta"}},
	})
	for _, want := range []string{"provider-a bundle; available gates: alpha", "provider-b component; available gates: beta"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q: %v", want, err)
		}
	}
}
