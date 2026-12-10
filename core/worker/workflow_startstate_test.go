package worker

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// ac2ProcessYAML is local to this file. Its initial state is a non-work state
// that walks to an IMPLEMENT work state, while the status under test is a
// different DESIGN work state. Honouring StartState and restarting at initial
// therefore produce different first engine prompts.
const ac2ProcessYAML = `
process:
  name: ac2-dispatch
  version: "1.0"
states:
  - name: todo
  - name: needs_design
    executor_action: design
    prompt_template: |
      You are in the DESIGN stage. Do NOT write implementation code yet.
  - name: in_progress
    executor_action: implement
    prompt_template: |
      You are in the IMPLEMENT stage. Write the code.
  - name: completed
    terminal: true
    terminal_kind: success
initial: todo
transitions:
  - from: todo
    to: [in_progress]
  - from: needs_design
    to: [in_progress]
  - from: in_progress
    to: [completed]
`

const startStateAliasYAML = `process:
  name: alias-only
  version: "1.0"
states:
  - name: escalated
    escalation_handler: escalated
  - name: done
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: escalated
transitions:
  - from: escalated
    to: [done]
`

func ac2Lease(start, target string) executor.TaskLease {
	lease := newTestLease("ac2-dispatch", start, target)
	lease.Workflow.ProcessYAML = ac2ProcessYAML
	return lease
}

func approvingGates() *wfMockGateRunner {
	return &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(names) > 0 {
			return approveResult(names[0]), nil
		}
		return approveResult("unknown"), nil
	}}
}

func TestWorkflowRunner_StartStateMembership(t *testing.T) {
	// These two cases are a discriminating PAIR and must both keep both
	// assertions. The named-work case proves StartState is honoured; the
	// empty case proves the process initial is still walked. Collapsing them
	// would make the test decorative.
	for _, tc := range []struct {
		name       string
		startState string
		wantPrompt string // stage marker that MUST appear
		notWant    string // stage marker that MUST NOT appear
	}{
		{"named_work_state_runs_design_not_implement", "needs_design", "DESIGN stage", "IMPLEMENT stage"},
		{"empty_start_walks_initial_to_implement", "", "IMPLEMENT stage", "DESIGN stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "ok"}}
			runner := NewWorkflowRunner(&wfMockBackend{}, func(_ string) (executor.RuntimeEngine, error) {
				return eng, nil
			}, &wfMockProvisioner{}, approvingGates())
			lease := ac2Lease(tc.startState, "completed")

			if err := runner.RunWorkflow(context.Background(), &lease); err != nil {
				t.Fatalf("RunWorkflow (StartState=%q): %v", tc.startState, err)
			}
			eng.mu.Lock()
			defer eng.mu.Unlock()
			if eng.executeCalls < 1 {
				t.Fatal("expected engine execution")
			}
			spec := string(eng.taskSpecs[0])
			if !strings.Contains(spec, tc.wantPrompt) {
				t.Errorf("first execution missing %s prompt; got %q", tc.wantPrompt, spec)
			}
			if strings.Contains(spec, tc.notWant) {
				t.Errorf("first execution got the %s prompt; StartState was ignored and the runner restarted at todo", tc.notWant)
			}
		})
	}

	t.Run("unknown_start_refused", func(t *testing.T) {
		eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "ok"}}
		runner := NewWorkflowRunner(&wfMockBackend{}, func(_ string) (executor.RuntimeEngine, error) {
			return eng, nil
		}, &wfMockProvisioner{}, &wfMockGateRunner{})
		lease := ac2Lease("not_a_state", "completed")

		err := runner.RunWorkflow(context.Background(), &lease)
		if err == nil {
			t.Fatal("expected refusal for unknown start state")
		}
		msg := err.Error()
		if !strings.Contains(msg, "not a state in process") {
			t.Errorf("error %q must say the state is not in the process", msg)
		}
		if !strings.Contains(msg, "not_a_state") || !strings.Contains(msg, "test-task-123") || !strings.Contains(msg, "ac2-dispatch") {
			t.Errorf("error %q must name the state, task id, and process", msg)
		}
		if !strings.Contains(msg, "role=start") {
			t.Errorf("error %q must name role=start", msg)
		}
		eng.mu.Lock()
		defer eng.mu.Unlock()
		if eng.executeCalls != 0 {
			t.Errorf("engine Execute called %d times; want 0", eng.executeCalls)
		}
	})

	t.Run("unknown_target_refused", func(t *testing.T) {
		eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "ok"}}
		runner := NewWorkflowRunner(&wfMockBackend{}, func(_ string) (executor.RuntimeEngine, error) {
			return eng, nil
		}, &wfMockProvisioner{}, &wfMockGateRunner{})
		lease := ac2Lease("needs_design", "not_a_state")

		err := runner.RunWorkflow(context.Background(), &lease)
		if err == nil {
			t.Fatal("expected refusal for unknown target state")
		}
		msg := err.Error()
		if !strings.Contains(msg, "not a state in process") || !strings.Contains(msg, "role=target") {
			t.Errorf("error %q must refuse target membership", msg)
		}
		eng.mu.Lock()
		defer eng.mu.Unlock()
		if eng.executeCalls != 0 {
			t.Errorf("engine Execute called %d times; want 0", eng.executeCalls)
		}
	})

	t.Run("alias_no_longer_rewrites_and_is_refused", func(t *testing.T) {
		// The old subtest in this position asserted the host-side alias rewrite
		// (waiting_for_human -> escalated). ADR 0015 deleted that rewrite, so the
		// correct outcome is now a refusal: the host no longer fabricates a state
		// name to make an out-of-process cursor fit.
		eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "ok"}}
		runner := NewWorkflowRunner(&wfMockBackend{}, func(_ string) (executor.RuntimeEngine, error) {
			return eng, nil
		}, &wfMockProvisioner{}, &wfMockGateRunner{})
		lease := newTestLease("alias-only", "waiting_for_human", "done")
		lease.Workflow.ProcessYAML = startStateAliasYAML

		err := runner.RunWorkflow(context.Background(), &lease)
		if err == nil {
			t.Fatal("expected refusal: the fixture declares no waiting_for_human state")
		}
		msg := err.Error()
		if !strings.Contains(msg, "not a state in process") {
			t.Errorf("error %q must say the state is not in the process", msg)
		}
		if !strings.Contains(msg, "waiting_for_human") {
			t.Errorf("error %q must name the refused state", msg)
		}
		if !strings.Contains(msg, "role=start") {
			t.Errorf("error %q must name role=start", msg)
		}
		eng.mu.Lock()
		defer eng.mu.Unlock()
		if eng.executeCalls != 0 {
			t.Errorf("engine Execute called %d times; want 0", eng.executeCalls)
		}
	})
}
