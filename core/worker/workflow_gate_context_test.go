package worker

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

type contextObservation struct {
	scope process.GateContextScope
	calls int
}

func (v *contextObservation) ObserveGateContext(_ context.Context, _ *process.ProcessDefinition, scope process.GateContextScope) (func(context.Context) error, error) {
	v.scope = scope
	v.calls++
	return nil, nil
}

func TestWorkerGateContextSelection(t *testing.T) {
	base := `process: {name: fixture}
initial: active
states:
 - {name: active, executor_action: execute}
 - {name: intermediate}
 - {name: done, terminal: true, terminal_kind: success}
 - {name: other, terminal: true, terminal_kind: success}
transitions:
 - {from: active, to: [intermediate, other]}
 - {from: intermediate, to: [done]}
gates: {inspect: {}, audit: {}}
gate_bindings:
 - {transition: {from: intermediate, to: done}, gate: inspect}
 - {transition: {from: intermediate, to: done}, gate: audit, auto: true}
 - {transition: {from: active, to: other}, gate: inspect}
`
	for _, tc := range []struct {
		name, start, target string
		mode                executor.ExecutionMode
		change              func(*process.ProcessDefinition)
		plan                *WorkflowRangePlan
		want                []int
	}{
		{name: "direct work edge wins declared order", start: "active", target: "done", want: []int{2}},
		{name: "lookahead all bindings regardless auto", start: "active", target: "done", change: func(d *process.ProcessDefinition) { d.GateBindings = d.GateBindings[:2] }, want: []int{0, 1}},
		{name: "non-work automatic only", start: "intermediate", target: "done", want: []int{1}},
		{name: "arrived target", start: "intermediate", target: "intermediate"},
		{name: "start after binding", start: "done", target: "done"},
		{name: "range incoming End", start: "active", target: "done", plan: &WorkflowRangePlan{Range: WorkflowRange{Entry: "active", End: "done"}, States: []string{"active", "intermediate", "done"}}, want: []int{0, 1}},
		{name: "range excludes outgoing End", start: "active", target: "intermediate", plan: &WorkflowRangePlan{Range: WorkflowRange{Entry: "active", End: "intermediate"}, States: []string{"active", "intermediate"}}},
		{name: "outcome-dependent hook is a boundary", start: "active", target: "done", change: func(d *process.ProcessDefinition) {
			s := d.States["active"]
			s.ArtifactHook = &process.ArtifactHook{}
			d.States["active"] = s
		}},
		{name: "stage mode does not consume next work gate", start: "active", target: "done", mode: executor.ExecutionAdhoc, change: func(d *process.ProcessDefinition) {
			d.GateBindings = d.GateBindings[:2]
			s := d.States["intermediate"]
			s.ExecutorAction = "execute"
			d.States["intermediate"] = s
		}, want: []int{0, 1}},
		{name: "cycle terminates", start: "intermediate", target: "other", change: func(d *process.ProcessDefinition) { d.Transitions["intermediate"] = []string{"intermediate"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, err := process.ParseAndValidate([]byte(base), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(def)
			}
			mode := tc.mode
			if mode == "" {
				mode = executor.ExecutionLegacy
			}
			v := &contextObservation{}
			if err := ValidateWorkerGateContext(t.Context(), def, tc.start, tc.target, mode, tc.plan, v); err != nil {
				t.Fatal(err)
			}
			if v.calls != 1 || !reflect.DeepEqual(v.scope.Bindings, tc.want) {
				t.Fatalf("selected=%v want=%v calls=%d", v.scope.Bindings, tc.want, v.calls)
			}
		})
	}
}

func TestWorkerGateSelectionMatchesExecution(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		auto         bool
		start        string
		work         int
	}{
		{name: "work nonautomatic", action: "executor_action: execute", start: "active", work: 1},
		{name: "non-work automatic", auto: true, start: "active"},
		{name: "non-work manual", start: "active"},
		{name: "already at target", action: "executor_action: execute", start: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf(`process: {name: fixture}
initial: active
states:
 - name: active
   %s
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: active, to: [done]}
gates: {inspect: {}}
gate_bindings:
 - {transition: {from: active, to: done}, gate: inspect, auto: %t}
`, tc.action, tc.auto)
			def, err := process.ParseAndValidate([]byte(raw), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			predicted := &contextObservation{}
			if err := ValidateWorkerGateContext(t.Context(), def, tc.start, "done", executor.ExecutionLegacy, nil, predicted); err != nil {
				t.Fatal(err)
			}
			engine := &wfMockEngine{}
			backend := &wfMockBackend{}
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				return approveResult(names[0]), nil
			}}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
			runner.SetGateContextValidator(&contextObservation{})
			lease := newTestLease("fixture", tc.start, "done")
			lease.Workflow.ProcessYAML = raw
			want := namesForBindings(def, predicted.scope.Bindings)
			err = runner.RunWorkflow(t.Context(), &lease)
			if len(want) == 0 {
				if !isHandledOutcome(err) || len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != executor.EscalationReasonNoEvaluatedGatePass {
					t.Fatalf("gated workflow without a selected evaluator: err=%v escalations=%v", err, backend.escalateCalls)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gates.calls, want) || engine.executeCalls != tc.work {
				t.Fatalf("predicted gates=%v actual=%v engines=%d", want, gates.calls, engine.executeCalls)
			}
		})
	}
}
