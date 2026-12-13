package process

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const opaqueWorkflow = `process: {name: fixture}
initial: a
states: [{name: a}, {name: b, terminal: true, terminal_kind: success}]
transitions: [{from: a, to: [b]}]
gates: {probe: {}}
gate_bindings:
 - transition: {from: a, to: b}
   gate: probe
`

func TestGateBindingOptionsOpaque(t *testing.T) {
	for _, extra := range []string{"", "   z: [null, true, 1]\n   a: {x: abc}\n", "   a: {x: abc}\n   z: [null,true,1]\n"} {
		d, err := ParseAndValidate([]byte(opaqueWorkflow+extra), "fixture")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(d.GateBindings[0])
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		want := ""
		if extra != "" {
			want = `{"a":{"x":"abc"},"z":[null,true,1]}`
		}
		if string(fields["options"]) != want {
			t.Errorf("binding %s want options %q", raw, want)
		}
	}
	for _, extra := range []string{"   Gate: other", "   9: x", "   x: {1: true}", "   x: .nan", "   x: !!set {abc: null}", "   x: {a: 1, a: 2}", "   auto: bad", "   on_unavailable: null", " - {transition: {from: a, to: b}, gate: probe, x: 1}"} {
		if _, err := ParseAndValidate([]byte(opaqueWorkflow+extra), "fixture"); err == nil {
			t.Errorf("accepted %s", extra)
		}
	}
}

func TestGateBindingConditionalContext(t *testing.T) {
	def, err := ParseAndValidate([]byte(opaqueWorkflow+"   payload: null"), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	var support WorkerContextSupport
	if err := json.Unmarshal([]byte(`{"supported":false,"reason":"missing","binding_validation":true}`), &support); err != nil {
		t.Fatal(err)
	}
	decl := map[string]GateContextDeclaration{"probe": {Name: "probe", WorkerContext: &support}}
	scope := GateContextScope{Worker: true, Bindings: []int{0}}
	if err := ValidateGateContext(def, decl, scope); err == nil || !strings.Contains(err.Error(), "gate_bindings[0]") {
		t.Fatal(err)
	}
	if string(def.GateBindings[0].Options) != `{"payload":null}` {
		t.Fatalf("lost explicit null: %s", def.GateBindings[0].Options)
	}
	second := def.GateBindings[0]
	second.From = "b"
	def.GateBindings = append(def.GateBindings, second)
	scope.Bindings = append(scope.Bindings, 1)
	calls := 0
	err = ValidateGateBindings(def, decl, scope, func(i int, b GateBinding) error {
		calls++
		if i == 1 {
			return errors.New("second occurrence refused")
		}
		return nil
	})
	if calls != 2 || err == nil || !strings.Contains(err.Error(), "gate_bindings[1]") || !strings.Contains(err.Error(), "second occurrence refused") {
		t.Fatalf("calls=%d error=%v", calls, err)
	}
}
