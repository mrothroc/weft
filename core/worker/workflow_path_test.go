package worker

import (
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestResolveWorkflowCursor(t *testing.T) {
	def := &process.ProcessDefinition{
		Name: "pipeline", Initial: "entry",
		States: map[string]process.State{
			"entry":  {},
			"first":  {Name: "first", Terminal: true, TerminalOrder: 1},
			"later":  {Name: "later", Terminal: true, TerminalOrder: 2},
			"failed": {Name: "failed", Terminal: true, TerminalKind: process.TerminalKindFailure},
		},
	}
	for _, tc := range []struct {
		name, start, target, wantStart, wantTarget, wantErr string
	}{
		{name: "defaults", wantStart: "entry", wantTarget: "first"},
		{name: "explicit bounds can coincide", start: "later", target: "later", wantStart: "later", wantTarget: "later"},
		{name: "invalid start takes precedence", start: "missing", target: "unknown",
			wantErr: `workflow: task task-1 state "missing" is not a state in process "pipeline"; refusing to run (role=start)`},
		{name: "invalid target", target: "unknown",
			wantErr: `workflow: task task-1 state "unknown" is not a state in process "pipeline"; refusing to run (role=target)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start, target, err := resolveWorkflowCursor(def, "task-1", tc.start, tc.target)
			var message string
			if err != nil {
				message = err.Error()
			}
			if start != tc.wantStart || target != tc.wantTarget || message != tc.wantErr {
				t.Fatalf("cursor = (%q, %q, %v), want (%q, %q, %q)", start, target, err, tc.wantStart, tc.wantTarget, tc.wantErr)
			}
		})
	}
}

func TestSelectWorkflowSuccessor(t *testing.T) {
	def := &process.ProcessDefinition{
		States:      map[string]process.State{"entry": {}, "first": {}, "preferred": {}},
		Transitions: map[string][]string{"entry": {"entry", "first", "preferred"}},
	}
	sm := process.NewStateMachine(def)
	plan := &WorkflowRangePlan{States: []string{"entry", "first"}}
	for _, tc := range []struct {
		name, from, target, want string
		plan                     *WorkflowRangePlan
	}{
		{name: "prefer legal target", from: "entry", target: "preferred", want: "preferred"},
		{name: "first legal edge", from: "entry", target: "unknown", want: "first"},
		{name: "follow range", from: "entry", target: "preferred", plan: plan, want: "first"},
		{name: "stop at range end", from: "first", plan: plan},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, ok := selectWorkflowSuccessor(def, sm, tc.plan, tc.from, tc.target)
			if next != tc.want || ok != (tc.want != "") {
				t.Fatalf("successor = (%q, %t), want (%q, %t)", next, ok, tc.want, tc.want != "")
			}
		})
	}
}

func TestSelectWorkflowWorkGate(t *testing.T) {
	plan := &WorkflowRangePlan{Range: WorkflowRange{End: "done"}, States: []string{"entry", "mid", "done"}}
	for _, tc := range []struct {
		name, from, to string
		mode           executor.ExecutionMode
		plan           *WorkflowRangePlan
		midWork        bool
		direct         bool
		wantGates      []string
		found          bool
	}{
		{name: "direct edge wins", mode: executor.ExecutionStaged, direct: true,
			from: "entry", to: "done", wantGates: []string{"first", "second"}, found: true},
		{name: "two hops through non-work", mode: executor.ExecutionStaged,
			from: "mid", to: "done", wantGates: []string{"two-hop"}, found: true},
		{name: "staged guard preserves intervening work", mode: executor.ExecutionStaged, midWork: true,
			from: "mid", to: "done", wantGates: []string{"two-hop"}},
		{name: "legacy allows intervening work", mode: executor.ExecutionLegacy, midWork: true,
			from: "mid", to: "done", wantGates: []string{"two-hop"}, found: true},
		{name: "range follows admitted edges", mode: executor.ExecutionStaged, direct: true, plan: plan,
			from: "mid", to: "done", wantGates: []string{"two-hop"}, found: true},
		{name: "range stops lookahead at work", mode: executor.ExecutionLegacy, midWork: true, plan: plan},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := &process.ProcessDefinition{
				States:      map[string]process.State{"entry": {ExecutorAction: "execute"}, "mid": {}, "done": {}},
				Transitions: map[string][]string{"entry": {"mid", "done"}, "mid": {"done"}},
				GateBindings: []process.GateBinding{
					{From: "mid", To: "done", Gate: "two-hop"},
				},
			}
			if tc.midWork {
				def.States["mid"] = process.State{ExecutorAction: "execute"}
			}
			if tc.direct {
				def.GateBindings = append(def.GateBindings,
					process.GateBinding{From: "entry", To: "done", Gate: "first"},
					process.GateBinding{From: "entry", To: "done", Gate: "second"})
			}
			gates, from, to, found := selectWorkflowWorkGate(def, process.NewStateMachine(def), tc.plan, "entry", tc.mode)
			if !slices.Equal(gates, tc.wantGates) || from != tc.from || to != tc.to || found != tc.found {
				t.Fatalf("work gate = (%v, %q, %q, %t), want (%v, %q, %q, %t)",
					gates, from, to, found, tc.wantGates, tc.from, tc.to, tc.found)
			}
		})
	}
}

func TestSelectWorkflowPredecessor(t *testing.T) {
	def := &process.ProcessDefinition{Transitions: map[string][]string{
		"early": {"check"}, "near": {"check"}, "non-work": {"check"}, "later": {"check"}, "outside": {"check"},
	}}
	work := map[string]bool{"early": true, "near": true, "later": true, "outside": true}
	plan := &WorkflowRangePlan{States: []string{"early", "near", "non-work", "check", "later"}}
	if got := selectWorkflowPredecessor(def, work, plan, "check"); got != "near" {
		t.Fatalf("range predecessor = %q, want nearest earlier work state %q", got, "near")
	}
	plan.States = []string{"non-work", "check", "later"}
	if got := selectWorkflowPredecessor(def, work, plan, "check"); got != "" {
		t.Fatalf("range predecessor = %q, want no eligible work state", got)
	}
	if got := selectWorkflowPredecessor(def, work, nil, "check"); !work[got] {
		t.Fatalf("full workflow predecessor = %q, want any work state with a declared edge to check", got)
	}
	if got := selectWorkflowPredecessor(def, map[string]bool{"outside": true}, nil, "check"); got != "outside" {
		t.Fatalf("full workflow predecessor = %q, want %q", got, "outside")
	}
}
