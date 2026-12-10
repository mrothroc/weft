package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// The workflow runner must classify the FINAL state of a run by its declared
// terminal_kind. A run that ends on a TerminalKindFailure state is a failure:
// it reports Fail and returns HandledRunError. A run that ends on a
// TerminalKindSuccess state reports Complete exactly once and returns nil.
//
// These fixtures are non-work start states, so no engine execution and no gate
// evaluation is involved: the state loop's only job is to route to a terminal
// and classify it.

// terminalKindProcessYAML has a non-work start state whose only legal edge
// reaches a failure-kind terminal. The success-kind terminal is declared so
// that an empty TargetState (findFirstTerminal) selects a SUCCESS target and
// the failure terminal is reached through the loop's terminal safety break.
const terminalKindProcessYAML = `
process: {name: terminal-kind}
initial: triaged
states:
 - {name: triaged}
 - {name: abandoned, terminal: true, terminal_kind: failure}
 - {name: shipped, terminal: true, terminal_kind: success}
transitions:
 - {from: triaged, to: [abandoned]}
`

// terminalKindSuccessProcessYAML is the control: the only terminal is
// success-kind, so the same routing must report Complete.
const terminalKindSuccessProcessYAML = `
process: {name: terminal-kind-success}
initial: triaged
states:
 - {name: triaged}
 - {name: shipped, terminal: true, terminal_kind: success}
transitions:
 - {from: triaged, to: [shipped]}
`

// terminalKindReporter reuses the shared wfMockBackend (Complete/Fail/Escalate
// call recording, workflow-state entry acknowledgment) and adds the two things
// this file's assertions need: the Fail REASON, and an injectable refusal.
type terminalKindReporter struct {
	wfMockBackend
	failErr     error
	failReasons []string
}

func (r *terminalKindReporter) Fail(ctx context.Context, token, reason string) error {
	r.failReasons = append(r.failReasons, reason)
	if err := r.wfMockBackend.Fail(ctx, token, reason); err != nil {
		return err
	}
	return r.failErr
}

// newTerminalKindLease builds a lease whose inline process definition is
// supplied by the caller. No engine output or gate result is consulted.
func newTerminalKindLease(processYAML, target string) *executor.TaskLease {
	return &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
		TaskID:         "terminal-kind-task",
		LeaseToken:     "terminal-kind-token",
		RequiredEngine: "engine",
		TaskSpec:       []byte("{}"),
		Workflow: &executor.WorkflowSpec{
			ProcessYAML: processYAML,
			StartState:  "triaged",
			TargetState: target,
		},
	}
}

func newTerminalKindRunner(reporter *terminalKindReporter) *WorkflowRunner {
	return NewWorkflowRunner(
		reporter,
		func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil },
		&wfMockProvisioner{},
		&wfMockGateRunner{},
	)
}

// assertFailureReport asserts exactly one accepted Fail whose reason names the
// failure terminal, and no Complete.
func assertFailureReport(t *testing.T, reporter *terminalKindReporter, state string) {
	t.Helper()
	if len(reporter.completeCalls) != 0 {
		t.Errorf("Complete called %d time(s) for a failure terminal; want 0", len(reporter.completeCalls))
	}
	if len(reporter.failReasons) != 1 {
		t.Fatalf("Fail calls = %d (%v), want exactly 1", len(reporter.failReasons), reporter.failReasons)
	}
	reason := reporter.failReasons[0]
	if reason == "" {
		t.Fatal("Fail reason is empty; it must name the terminal state")
	}
	if !strings.Contains(reason, state) {
		t.Errorf("Fail reason %q does not name the terminal state %q", reason, state)
	}
}

// TestWorkflowRunnerFailureTerminalKindReportsFail covers the loop's terminal
// safety break: the target is a SUCCESS terminal, but the start state's only
// legal edge routes to a FAILURE terminal. Classifying the FINAL state must
// report Fail, not Complete success.
func TestWorkflowRunnerFailureTerminalKindReportsFail(t *testing.T) {
	reporter := &terminalKindReporter{}
	runner := newTerminalKindRunner(reporter)
	lease := newTerminalKindLease(terminalKindProcessYAML, "") // empty -> findFirstTerminal selects the success terminal

	err := runner.RunWorkflow(context.Background(), lease)
	assertFailureReport(t, reporter, "abandoned")
	assertHandled(t, err)
}

// TestWorkflowRunnerFailureTerminalKindAsTargetReportsFail covers the other
// loop exit: current == target where target itself is the failure terminal.
// The classification must be on the final state, not only in the break branch.
func TestWorkflowRunnerFailureTerminalKindAsTargetReportsFail(t *testing.T) {
	reporter := &terminalKindReporter{}
	runner := newTerminalKindRunner(reporter)
	lease := newTerminalKindLease(terminalKindProcessYAML, "abandoned")

	err := runner.RunWorkflow(context.Background(), lease)
	assertFailureReport(t, reporter, "abandoned")
	assertHandled(t, err)
}

// TestWorkflowRunnerFailureTerminalKindRefusedFailReport asserts that a
// refused Fail submission becomes a TerminalReportError naming the failed
// report kind, and never reaches Complete.
func TestWorkflowRunnerFailureTerminalKindRefusedFailReport(t *testing.T) {
	cause := errors.New("fail submission refused")
	reporter := &terminalKindReporter{failErr: cause}
	runner := newTerminalKindRunner(reporter)
	lease := newTerminalKindLease(terminalKindProcessYAML, "abandoned")

	err := runner.RunWorkflow(context.Background(), lease)
	if len(reporter.completeCalls) != 0 {
		t.Errorf("Complete called %d time(s) after a refused failure report; want 0", len(reporter.completeCalls))
	}
	assertTerminalError(t, err, string(executor.TerminalReportFail), cause)
}

// TestWorkflowRunnerSuccessTerminalKindReportsComplete is the control: the same
// routing shape ending on a success-kind terminal still reports Complete exactly
// once and returns nil.
func TestWorkflowRunnerSuccessTerminalKindReportsComplete(t *testing.T) {
	reporter := &terminalKindReporter{}
	runner := newTerminalKindRunner(reporter)
	lease := newTerminalKindLease(terminalKindSuccessProcessYAML, "")

	err := runner.RunWorkflow(context.Background(), lease)
	if err != nil {
		t.Fatalf("success terminal returned error: %v", err)
	}
	if len(reporter.completeCalls) != 1 {
		t.Errorf("Complete calls = %d, want exactly 1", len(reporter.completeCalls))
	}
	if len(reporter.failReasons) != 0 {
		t.Errorf("Fail called for a success terminal: %v", reporter.failReasons)
	}
}
