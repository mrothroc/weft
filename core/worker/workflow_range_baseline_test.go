package worker

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

const boundedWorkflow = `process: {name: opaque-bounded}
initial: alpha
states:
 - {name: alpha, executor_action: transform}
 - {name: beta, executor_action: transform}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
gate_bindings:
 - {transition: {from: alpha, to: beta}, gate: inside, auto: true}
 - {transition: {from: alpha, to: beta}, gate: auxiliary, auto: true}
 - {transition: {from: beta, to: omega}, gate: outside, auto: true}
gates: {inside: {}, auxiliary: {}, outside: {}}
`

type rangeBoundaryBackend struct {
	entryOrderBackend
	completeErr error
	completedAt string
}

func (b *rangeBoundaryBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	if len(b.entries) > 0 {
		b.completedAt = b.entries[len(b.entries)-1]
	}
	if b.completeErr != nil {
		return b.completeErr
	}
	return b.wfMockBackend.Complete(ctx, token, result)
}
func configureRangeTest(t *testing.T, runner *WorkflowRunner, yaml, entry, end string) *WorkflowRangePlan {
	t.Helper()
	def, err := process.ParseProcessYAML([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := CompileWorkflowRange(def, WorkflowRange{Entry: entry, End: end})
	if err != nil {
		t.Fatal(err)
	}
	configurable, ok := any(runner).(interface{ SetWorkflowRange(*WorkflowRangePlan) })
	if !ok {
		t.Fatal("bounded execution configuration is unavailable")
	}
	configurable.SetWorkflowRange(plan)
	return plan
}
func TestWorkflowRangeStopsBeforeEndWorkAndOutsideGates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, endWork := range []bool{true, false} {
		t.Run(map[bool]string{true: "work endpoint", false: "nonwork endpoint"}[endWork], func(t *testing.T) {
			yaml := boundedWorkflow
			if !endWork {
				yaml = strings.Replace(yaml, "name: beta, executor_action: transform", "name: beta", 1)
			}
			backend := &rangeBoundaryBackend{}
			engine := &wfMockEngine{}
			gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				return &gate.RunResult{Accepted: true}, nil
			}}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
			plan := configureRangeTest(t, runner, yaml, "alpha", "beta")
			// Configuration owns a copy; later caller mutation cannot widen its boundary.
			plan.Range.End = "omega"
			plan.States[1] = "omega"
			lease := newTestLease("opaque-bounded", "alpha", "omega")
			lease.Workflow.ProcessYAML = yaml
			if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
				t.Fatal(err)
			}
			if engine.executeCalls != 1 || !reflect.DeepEqual(gates.calls, []string{"inside", "auxiliary"}) {
				t.Fatalf("engines=%d gates=%v; want one engine and [inside auxiliary]", engine.executeCalls, gates.calls)
			}
			if !reflect.DeepEqual(backend.entries, []string{"alpha", "beta"}) || backend.completedAt != "beta" || len(backend.completeCalls) != 1 {
				t.Fatalf("entries=%v complete at=%s count=%d", backend.entries, backend.completedAt, len(backend.completeCalls))
			}
		})
	}
}
func TestWorkflowRangeFinalAcknowledgmentAndDelivery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, failure := range []string{"entry", "completion"} {
		t.Run(failure, func(t *testing.T) {
			b := &rangeBoundaryBackend{}
			if failure == "entry" {
				b.failState = "beta"
			} else {
				b.completeErr = errors.New("terminal receipt unavailable")
			}
			engine := &wfMockEngine{}
			runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{})
			configureRangeTest(t, runner, boundedWorkflow, "alpha", "beta")
			lease := newTestLease("opaque-bounded", "alpha", "omega")
			lease.Workflow.ProcessYAML = boundedWorkflow
			err := runner.RunWorkflow(t.Context(), &lease)
			if err == nil || len(b.completeCalls) != 0 {
				t.Fatalf("false completion after %s refusal: %v", failure, err)
			}
			if failure == "completion" {
				var terminal *executor.TerminalReportError
				if !errors.As(err, &terminal) {
					t.Fatalf("missing delivery error: %v", err)
				}
			}
		})
	}
}
func TestWorkflowRangeRevisionBudgetAndGateParity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	yaml := strings.Replace(boundedWorkflow, "name: beta, executor_action: transform", "name: beta", 1)
	yaml = strings.Replace(yaml, "from: beta, to: [omega]", "from: beta, to: [alpha, omega]", 1)
	for _, budget := range []int{0, 1} {
		t.Run(map[int]string{0: "exhausted", 1: "revision succeeds"}[budget], func(t *testing.T) {
			b := &rangeBoundaryBackend{}
			engine := &wfMockEngine{}
			attempt := 0
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				if names[0] == "outside" {
					attempt++
					if attempt == 1 {
						return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Description: "revise"}}}, nil
					}
				}
				return &gate.RunResult{Accepted: true}, nil
			}}
			runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
			configureRangeTest(t, runner, yaml, "alpha", "omega")
			lease := newTestLease("opaque-bounded", "alpha", "omega")
			lease.Workflow.ProcessYAML = yaml
			lease.Contract.RevisionBudget = budget
			err := runner.RunWorkflow(t.Context(), &lease)
			if budget == 0 {
				if err == nil || len(b.escalateCalls) != 1 || engine.executeCalls != 1 {
					t.Fatalf("budget bypass: engines=%d escalations=%d err=%v", engine.executeCalls, len(b.escalateCalls), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if engine.executeCalls != 2 || !reflect.DeepEqual(gates.calls, []string{"inside", "auxiliary", "outside", "inside", "auxiliary", "outside"}) {
				t.Fatalf("revision engines=%d gates=%v", engine.executeCalls, gates.calls)
			}
		})
	}
}

func TestWorkflowRangeBoundaryStopsGateLookahead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	yaml := strings.ReplaceAll(boundedWorkflow, " - {transition: {from: alpha, to: beta}, gate: inside, auto: true}\n", "")
	yaml = strings.ReplaceAll(yaml, " - {transition: {from: alpha, to: beta}, gate: auxiliary, auto: true}\n", "")
	yaml = strings.Replace(yaml, "name: beta, executor_action: transform", "name: beta", 1)
	b := &rangeBoundaryBackend{}
	engine := &wfMockEngine{}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: true}, nil
	}}
	runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	configureRangeTest(t, runner, yaml, "alpha", "beta")
	lease := newTestLease("opaque-bounded", "alpha", "omega")
	lease.Workflow.ProcessYAML = yaml
	if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
		t.Fatal(err)
	}
	if len(gates.calls) != 0 || engine.executeCalls != 1 || !reflect.DeepEqual(b.entries, []string{"alpha", "beta"}) {
		t.Fatalf("lookahead escaped: gates=%v engines=%d entries=%v", gates.calls, engine.executeCalls, b.entries)
	}
}
func TestWorkflowRangeRetryOutsideEntryRefuses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	yaml := strings.Replace(boundedWorkflow, "name: beta, executor_action: transform", "name: beta", 1)
	b := &rangeBoundaryBackend{}
	engine := &wfMockEngine{}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Description: "revise"}}}, nil
	}}
	runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	configureRangeTest(t, runner, yaml, "beta", "omega")
	lease := newTestLease("opaque-bounded", "beta", "omega")
	lease.Workflow.ProcessYAML = yaml
	err := runner.RunWorkflow(t.Context(), &lease)
	if err == nil || engine.executeCalls != 0 || len(b.escalateCalls) != 1 || b.escalateCalls[0].event.Reason != "RANGE_REVISION_OUTSIDE" {
		t.Fatalf("outside revision: engines=%d events=%+v err=%v", engine.executeCalls, b.escalateCalls, err)
	}
}
func TestWorkflowRangePlanMismatchBeforeProvision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	provisioner := &wfMockProvisioner{rootDir: t.TempDir()}
	runner := NewWorkflowRunner(&wfMockBackend{}, func(string) (executor.RuntimeEngine, error) { t.Fatal("mismatch invoked engine"); return nil, nil }, provisioner, workerAcceptingGateRunner{})
	configureRangeTest(t, runner, boundedWorkflow, "alpha", "beta")
	lease := newTestLease("opaque-bounded", "beta", "omega")
	lease.Workflow.ProcessYAML = boundedWorkflow
	err := runner.RunWorkflow(t.Context(), &lease)
	var refusal *RangeError
	if !errors.As(err, &refusal) || provisioner.provisioned != 0 {
		t.Fatalf("mismatched plan admitted provisioning: %v", err)
	}
}

func TestWorkflowRangeNonWorkBindingsAllRun(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	yaml := strings.Replace(boundedWorkflow, "name: alpha, executor_action: transform", "name: alpha", 1)
	backend := &rangeBoundaryBackend{}
	engine := &wfMockEngine{}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: true}, nil
	}}
	runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	configureRangeTest(t, runner, yaml, "alpha", "beta")
	lease := newTestLease("opaque-bounded", "alpha", "omega")
	lease.Workflow.ProcessYAML = yaml
	if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
		t.Fatal(err)
	}
	if engine.executeCalls != 0 || !reflect.DeepEqual(gates.calls, []string{"inside", "auxiliary"}) {
		t.Fatalf("nonwork range engines=%d gates=%v; want [inside auxiliary]", engine.executeCalls, gates.calls)
	}
}

func TestWorkflowRangeAllIncludedWorkRuns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	yaml := strings.ReplaceAll(boundedWorkflow, " - {transition: {from: alpha, to: beta}, gate: inside, auto: true}\n", "")
	yaml = strings.ReplaceAll(yaml, " - {transition: {from: alpha, to: beta}, gate: auxiliary, auto: true}\n", "")
	b := &rangeBoundaryBackend{}
	engine := &wfMockEngine{}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: true}, nil
	}}
	runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	configureRangeTest(t, runner, yaml, "alpha", "omega")
	lease := newTestLease("opaque-bounded", "alpha", "omega")
	lease.Workflow.ProcessYAML = yaml
	if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
		t.Fatal(err)
	}
	if engine.executeCalls != 2 || !reflect.DeepEqual(gates.calls, []string{"outside"}) || !reflect.DeepEqual(b.entries, []string{"alpha", "beta", "omega"}) {
		t.Fatalf("lookahead skipped included work: engines=%d gates=%v entries=%v", engine.executeCalls, gates.calls, b.entries)
	}
}
