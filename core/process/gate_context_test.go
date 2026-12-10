package process

import (
	"errors"
	"strings"
	"testing"
)

func TestGateContextScopeAndPolicy(t *testing.T) {
	def := &ProcessDefinition{GateBindings: []GateBinding{{Gate: "inspect", From: "active", To: "done"}, {Gate: "inspect", From: "manual", To: "done"}}}
	declarations := map[string]GateContextDeclaration{"inspect": {Name: "inspect", Source: "fixture@1 manifest", WorkerContext: &WorkerContextSupport{Reason: "requires caller document"}}}
	for _, policy := range append(AcceptedOnUnavailable(), "") {
		def.GateBindings[0].OnUnavailable = policy
		def.GateBindings[0].AllowUnresolved = "external evaluator"
		err := ValidateGateContext(def, declarations, GateContextScope{Worker: true, Start: "active", Target: "done", Bindings: []int{0}})
		var incompatible *GateContextError
		if !errors.As(err, &incompatible) || incompatible.From != "active" || incompatible.Provider != "fixture@1 manifest" {
			t.Errorf("policy=%q did not refuse context: %v", policy, err)
			continue
		}
		for _, want := range []string{"inspect", "active", "done", "requires caller document", "move the binding"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("missing %q: %v", want, err)
			}
		}
	}
	for _, scope := range []GateContextScope{{Worker: true}, {Bindings: []int{0}}} {
		if err := ValidateGateContext(def, declarations, scope); err != nil {
			t.Fatal(err)
		}
	}
	err := ValidateGateContext(def, declarations, GateContextScope{Worker: true, Bindings: []int{1}})
	var incompatible *GateContextError
	if !errors.As(err, &incompatible) || incompatible.From != "manual" {
		t.Fatalf("duplicate name lost binding identity: %v", err)
	}
	for _, index := range []int{-1, 2} {
		if err := ValidateGateContext(def, declarations, GateContextScope{Worker: true, Bindings: []int{index}}); err == nil {
			t.Error("invalid occurrence accepted")
		}
	}
	for _, support := range []*WorkerContextSupport{nil, {Supported: true}} {
		declarations["inspect"] = GateContextDeclaration{Name: "inspect", WorkerContext: support}
		if err := ValidateGateContext(def, declarations, GateContextScope{Worker: true, Bindings: []int{0}}); err != nil {
			t.Fatal(err)
		}
	}
}
