package worker

import (
	"context"
	"reflect"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

type rangeContextObservation struct{ scope process.GateContextScope }

func (v *rangeContextObservation) ObserveGateContext(_ context.Context, _ *process.ProcessDefinition, s process.GateContextScope) (func(context.Context) error, error) {
	v.scope = s
	return nil, nil
}

const rangeContextFixture = `process: {name: fixture}
initial: entry
states:
 - {name: entry, executor_action: execute}
 - {name: end}
 - {name: finished, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [end]}
 - {from: end, to: [finished]}
gates: {inspect: {}, audit: {}}
gate_bindings:
 - {transition: {from: entry, to: end}, gate: inspect}
 - {transition: {from: end, to: finished}, gate: audit, auto: true}
`

func TestWorkerGateContextRangeUsesEffectiveEnd(t *testing.T) {
	def, err := process.ParseAndValidate([]byte(rangeContextFixture), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := CompileWorkflowRange(def, WorkflowRange{Entry: "entry", End: "end"})
	if err != nil {
		t.Fatal(err)
	}
	v := &rangeContextObservation{}
	if err := ValidateWorkerGateContext(t.Context(), def, "entry", "finished", executor.ExecutionLegacy, plan, v); err != nil {
		t.Fatal(err)
	}
	if v.scope.Target != "end" || !reflect.DeepEqual(v.scope.Bindings, []int{0}) {
		t.Fatalf("range scope target=%s bindings=%v; want arrival End and incoming binding only", v.scope.Target, v.scope.Bindings)
	}
}

func TestWorkerGateContextUniversalAndHandlerBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, start string
		change      func(*process.ProcessDefinition)
		want        []int
	}{
		{name: "universal preferred edge", start: "end", change: func(d *process.ProcessDefinition) { d.Transitions["end"] = nil; d.Universal = []string{"finished"} }, want: []int{1}},
		{name: "entered handler stops continuation", start: "entry", change: func(d *process.ProcessDefinition) {
			s := d.States["entry"]
			s.ExecutorAction = ""
			d.States["entry"] = s
			s = d.States["end"]
			s.EscalationHandler = "pause"
			d.States["end"] = s
		}},
		{name: "resumed handler start continues", start: "end", change: func(d *process.ProcessDefinition) {
			s := d.States["end"]
			s.EscalationHandler = "pause"
			d.States["end"] = s
		}, want: []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := process.ParseAndValidate([]byte(rangeContextFixture), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			tc.change(d)
			v := &rangeContextObservation{}
			if err := ValidateWorkerGateContext(t.Context(), d, tc.start, "finished", executor.ExecutionLegacy, nil, v); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(v.scope.Bindings, tc.want) {
				t.Fatalf("bindings=%v want=%v", v.scope.Bindings, tc.want)
			}
		})
	}
}
