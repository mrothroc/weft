package worker

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

const selectedExecutionBranch = `process: {name: selected-branch}
initial: entry
states:
 - {name: entry, executor_action: execute}
 - {name: selected, executor_action: execute}
 - {name: skipped, executor_action: execute}
 - {name: after_terminal, executor_action: execute}
 - {name: other, terminal: true, terminal_kind: success, terminal_order: 2}
 - {name: done, terminal: true, terminal_kind: success, terminal_order: 1, executor_action: execute}
transitions:
 - {from: entry, to: [skipped, selected]}
 - {from: selected, to: [other, done]}
 - {from: skipped, to: [done]}
 - {from: other, to: [after_terminal]}
 - {from: after_terminal, to: [done]}
gate_bindings:
 - {transition: {from: entry, to: selected}, gate: inspect}
`

const executionEscalationBoundary = `process: {name: human-boundary}
initial: entry
states:
 - {name: entry, executor_action: execute}
 - {name: decision, escalation_handler: operator, executor_action: execute}
 - {name: skipped, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [decision]}
 - {from: decision, to: [skipped]}
 - {from: skipped, to: [done]}
`

const executionTwoHopWork = `process: {name: two-hop-work}
initial: entry
states:
 - {name: entry, executor_action: execute}
 - {name: inspect, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [inspect]}
 - {from: inspect, to: [done]}
gate_bindings:
 - {transition: {from: inspect, to: done}, gate: check}
`

func TestExecutableStagesRunnerAgreement(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, start, target string
		budget                    int
		staged                    bool
		reject, report, rangeEnd  string
		calls                     int
		want                      []string
	}{
		{name: "selected branch", yaml: selectedExecutionBranch, report: "complete", want: []string{"entry", "selected"}},
		{name: "work-gate retry is deduplicated", yaml: selectedExecutionBranch, budget: 1, reject: "inspect", report: "complete", calls: 3, want: []string{"entry", "selected"}},
		{name: "rewind to unvisited work", yaml: workflowContractAutoRewind, budget: 1, reject: "remote_check", report: "complete", want: []string{"revising", "working"}},
		{name: "rewind with no credit", yaml: workflowContractAutoRewind, reject: "remote_check", report: "escalate", want: []string{"working"}},
		{name: "work target is arrival only", yaml: selectedExecutionBranch, target: "selected", report: "complete", want: []string{"entry"}},
		{name: "entry equals work target", yaml: executionEscalationBoundary, target: "entry", report: "complete"},
		{name: "human escalation arrival", yaml: executionEscalationBoundary, report: "escalate", want: []string{"entry"}},
		{name: "different terminal stops expansion", yaml: selectedExecutionBranch, target: "skipped", report: "complete", want: []string{"entry", "selected"}},
		{name: "staged mode preserves intervening work", yaml: executionTwoHopWork, staged: true, report: "complete", want: []string{"entry", "inspect"}},
		{name: "authorized range", yaml: boundedWorkflow, start: "alpha", target: "omega", rangeEnd: "beta", report: "complete", want: []string{"alpha"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Workflow = &executor.WorkflowSpec{ProcessYAML: tc.yaml, StartState: tc.start, TargetState: tc.target}
			f.lease.Contract.RevisionBudget = tc.budget
			def := parseExecutionBoundsFixture(t, tc.yaml)
			runner := f.runner(false, nil)
			if tc.staged {
				f.lease.Contract.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
				f.lease.Contract.ExecutorDefaults = executor.ExecutionSettingsSnapshot{f.lease.RequiredEngine: {Adapter: "fixture"}}
				runner.executionSettingsVersion = executor.ExecutionSettingsVersion
				runner.runStates = &artifactRunState{c: executor.RunStateContext{
					Run: f.lease.Run, ExecutionID: f.lease.ExecutionID, AuthorRef: "executor",
					Subject: executor.RunStateSubject{TaskRef: f.lease.TaskID}, Workflow: executor.RunStateWorkflow{SHA256: "sha"},
				}}
			}
			var plan *WorkflowRangePlan
			if tc.rangeEnd != "" {
				f.lease.Run.Placement = "adhoc"
				plan = configureRangeTest(t, runner, tc.yaml, tc.start, tc.rangeEnd)
			}
			profile, _ := executor.BuiltinPlacementExecutionProfile(f.lease.Run.Placement)
			stages, err := ExecutableStages(*f.lease.Workflow, def, profile, f.lease.Contract, plan)
			if err != nil {
				t.Fatal(err)
			}
			var invoked []string
			f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
				for _, event := range slices.Backward(f.trace.snapshot()) {
					if state, ok := strings.CutPrefix(event, "enter:"); ok {
						invoked = append(invoked, state)
						break
					}
				}
				return gate.StageOutput{Data: "output"}, nil
			}
			if tc.reject != "" {
				rejected := false
				f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
					if names[0] == tc.reject && !rejected {
						rejected = true
						return workflowContractReject(names[0]), nil
					}
					return approveResult(names[0]), nil
				}
			}
			err = runner.RunWorkflow(t.Context(), f.lease)
			if tc.report == "escalate" {
				assertHandled(t, err)
			} else if err != nil {
				t.Fatal(err)
			}
			f.trace.wantReports(t, tc.report)
			if len(invoked) != f.engine.calls {
				t.Fatalf("recorded stages %v for %d engine invocations", invoked, f.engine.calls)
			}
			if tc.calls != 0 && len(invoked) != tc.calls {
				t.Fatalf("runner invoked stages %v, want %d invocations", invoked, tc.calls)
			}
			slices.Sort(invoked)
			invoked = slices.Compact(invoked)
			selected := executableStageNames(stages)
			if !slices.Equal(invoked, selected) || !slices.Equal(selected, tc.want) {
				t.Fatalf("runner invoked %v, selector returned %v, want %v", invoked, selected, tc.want)
			}
		})
	}
}

func TestExecutableStagesStopsAtStageRefusal(t *testing.T) {
	yaml := strings.Replace(selectedExecutionBranch, "{name: selected, executor_action: execute}",
		"{name: selected, executor_action: execute, execution: {}}", 1)
	yaml = strings.Replace(yaml, "from: selected, to: [other, done]", "from: selected, to: [after_terminal]", 1)
	f := newWorkflowContractFixture(t)
	f.lease.Workflow = &executor.WorkflowSpec{ProcessYAML: yaml}
	def := parseExecutionBoundsFixture(t, yaml)
	profile, _ := executor.BuiltinPlacementExecutionProfile("pool")
	stages, err := ExecutableStages(*f.lease.Workflow, def, profile, f.lease.Contract, nil)
	if err != nil || !slices.Equal(executableStageNames(stages), []string{"entry"}) {
		t.Fatalf("refusal roster = %v, err = %v", executableStageNames(stages), err)
	}
	err = f.runner(false, nil).RunWorkflow(t.Context(), f.lease)
	var refusal *executor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported || refusal.State != "selected" || f.engine.calls != 1 {
		t.Fatalf("runner refusal = %v, engine calls = %d", err, f.engine.calls)
	}
}

func TestExecutableStagesRewindCreditAndCycle(t *testing.T) {
	yaml := `process: {name: cyclic-rewind}
initial: start
states:
 - {name: start, executor_action: execute}
 - {name: bridge}
 - {name: first_check}
 - {name: later_bridge}
 - {name: later_check}
 - {name: revise_a, executor_action: execute}
 - {name: revise_b, executor_action: execute}
 - {name: revise_twice, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: start, to: [bridge]}
 - {from: bridge, to: [first_check]}
 - {from: first_check, to: [done]}
 - {from: later_bridge, to: [later_check]}
 - {from: later_check, to: [start]}
 - {from: revise_a, to: [later_bridge, first_check]}
 - {from: revise_b, to: [first_check]}
 - {from: revise_twice, to: [later_bridge, later_check]}
gate_bindings:
 - {transition: {from: first_check, to: done}, gate: first, auto: true}
 - {transition: {from: later_check, to: start}, gate: later, auto: true}
 - {transition: {from: revise_a, to: later_bridge}, gate: revised}
 - {transition: {from: revise_twice, to: later_bridge}, gate: revised}
`
	def := parseExecutionBoundsFixture(t, yaml)
	profile, _ := executor.BuiltinPlacementExecutionProfile("pool")
	spec := executor.WorkflowSpec{ProcessYAML: yaml}
	for _, tc := range []struct {
		budget int
		want   []string
	}{
		{0, []string{"start"}},
		{1, []string{"revise_a", "revise_b", "start"}},
		{2, []string{"revise_a", "revise_b", "revise_twice", "start"}},
		{math.MaxInt, []string{"revise_a", "revise_b", "revise_twice", "start"}},
	} {
		stages, err := ExecutableStages(spec, def, profile, executor.TaskContract{RevisionBudget: tc.budget}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := executableStageNames(stages); !slices.Equal(got, tc.want) {
			t.Errorf("budget %d selected %v, want %v", tc.budget, got, tc.want)
		}
	}

	t.Run("zero-cost cycle", func(t *testing.T) {
		yaml := strings.Replace(executionTwoHopWork, "from: inspect, to: [done]", "from: inspect, to: [entry]", 1)
		yaml = strings.Split(yaml, "gate_bindings:")[0]
		def := parseExecutionBoundsFixture(t, yaml)
		stages, err := ExecutableStages(executor.WorkflowSpec{ProcessYAML: yaml}, def, profile, executor.TaskContract{}, nil)
		if err != nil || !slices.Equal(executableStageNames(stages), []string{"entry", "inspect"}) {
			t.Fatalf("cycle roster = %v, err = %v", executableStageNames(stages), err)
		}
	})
}

func TestExecutableStagesCanonicalSettings(t *testing.T) {
	yaml := strings.Replace(selectedExecutionBranch, "{name: selected, executor_action: execute}",
		"{name: selected, executor_action: execute, execution: {engine: alternate, model: 'pi/model:high', options: {effort: high}}}", 1)
	def := parseExecutionBoundsFixture(t, yaml)
	profile := namedBoundsProfile()
	contract := executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion}
	stages, err := ExecutableStages(executor.WorkflowSpec{ProcessYAML: yaml}, def, profile, contract, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(executableStageNames(stages), []string{"entry", "selected"}) || stages[0].Execution != nil ||
		!reflect.DeepEqual(stages[1].Execution, def.States["selected"].Execution) {
		t.Fatalf("unexpected stage settings: %+v", stages)
	}
}

func TestResolveWorkflowExecutionBounds(t *testing.T) {
	def := parseExecutionBoundsFixture(t, selectedExecutionBranch)
	profile := namedBoundsProfile()
	contract := executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion}
	for _, tc := range []struct {
		name, start, target, wantEntry, wantTarget, unknown, field string
		plan                                                       *WorkflowRangePlan
	}{
		{name: "defaults", wantEntry: "entry", wantTarget: "done"},
		{name: "explicit terminal", start: "selected", target: "other", wantEntry: "selected", wantTarget: "other"},
		{name: "unknown start", start: "missing", target: "unknown", unknown: `state "missing"`},
		{name: "unknown target", target: "unknown", unknown: `state "unknown"`},
		{name: "stage range", field: "stage_range", plan: &WorkflowRangePlan{Range: WorkflowRange{Entry: "entry", End: "done"}}},
		{name: "truncated target", target: "selected", field: "target_state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := executor.WorkflowSpec{StartState: tc.start, TargetState: tc.target}
			entry, target, err := ResolveWorkflowExecutionBounds(spec, def, profile, contract, tc.plan)
			switch {
			case tc.unknown != "":
				if err == nil || !strings.Contains(err.Error(), tc.unknown) {
					t.Fatalf("want unknown state %s, got %v", tc.unknown, err)
				}
			case tc.field != "":
				var refusal *executor.ExecutionPlacementError
				if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionFeatureUnsupported ||
					refusal.Capability != "stage_range" || refusal.Field != tc.field {
					t.Fatalf("want placement range refusal for %q, got %v", tc.field, err)
				}
			default:
				if err != nil || entry != tc.wantEntry || target != tc.wantTarget {
					t.Fatalf("bounds = (%q, %q, %v), want (%q, %q, nil)", entry, target, err, tc.wantEntry, tc.wantTarget)
				}
			}
		})
	}
}

func parseExecutionBoundsFixture(t *testing.T, yaml string) *process.ProcessDefinition {
	t.Helper()
	def, err := process.ParseProcessYAML([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func namedBoundsProfile() executor.PlacementExecutionProfile {
	return executor.NewPlacementExecutionProfile(executor.PlacementExecutionCapabilities{
		Name: "hosted", ExecutionSettingsVersion: executor.ExecutionSettingsVersion, RunStateVersion: 1,
	})
}

func executableStageNames(stages []ExecutableStage) []string {
	names := make([]string, 0, len(stages))
	for _, stage := range stages {
		names = append(names, stage.Name)
	}
	return names
}
