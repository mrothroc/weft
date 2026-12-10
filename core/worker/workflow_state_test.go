package worker

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// Existing fixtures explicitly accept entries so their unrelated assertions remain focused.
func (*wfMockBackend) EnterWorkflowState(context.Context, string, string, string) error { return nil }
func (benchmarkTaskSource) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}

type entryOrderBackend struct {
	wfMockBackend
	entries   []string
	edges     [][2]string
	failState string
	failErr   error
}

func (b *entryOrderBackend) EnterWorkflowState(_ context.Context, _ string, from string, state string) error {
	b.entries = append(b.entries, state)
	b.edges = append(b.edges, [2]string{from, state})
	if state == b.failState {
		return &executor.ProgressReportError{Outcome: "refused", Err: errors.New("entry refused")}
	}
	return nil
}
func (b *entryOrderBackend) Progress(ctx context.Context, token string, pct int, msg string) error {
	if len(b.entries) == 0 {
		return errors.New("progress before acknowledged entry")
	}
	return b.wfMockBackend.Progress(ctx, token, pct, msg)
}
func (b *entryOrderBackend) Fail(ctx context.Context, token, reason string) error {
	_ = b.wfMockBackend.Fail(ctx, token, reason)
	return b.failErr
}
func TestWorkflowStateEntryOrderingAndFailure(t *testing.T) {
	for _, failure := range []string{"", "before", "after", "delivery"} {
		t.Run(failure, func(t *testing.T) {
			b := &entryOrderBackend{failState: failure}
			if failure == "delivery" {
				b.failState = "before"
				b.failErr = errors.New("failure delivery unavailable")
			}
			engine := &wfMockEngine{output: gate.StageOutput{}}
			runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{})
			lease := terminalLease()
			lease.Workflow.ProcessYAML = `process: {name: entry}
initial: before
states:
 - {name: before, executor_action: execute}
 - {name: after, terminal: true, terminal_kind: success}
transitions:
 - {from: before, to: [after]}
`
			lease.Workflow.StartState = "before"
			lease.Workflow.TargetState = "after"
			err := runner.RunWorkflow(context.Background(), lease)
			if failure == "" {
				if err != nil || len(b.completeCalls) != 1 {
					t.Fatalf("entry success: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "workflow_state") {
				t.Fatalf("missing state refusal: %v", err)
			}
			if len(b.failCalls) != 1 || len(b.completeCalls) != 0 {
				t.Fatal("state refusal did not use one Fail")
			}
			if b.failState == "before" && (engine.executeCalls != 0 || len(b.progressCalls) != 0) {
				t.Fatal("continued after entry refusal")
			}
			var terminal *executor.TerminalReportError
			if errors.As(err, &terminal) != (failure == "delivery") {
				t.Fatalf("wrong delivery outcome: %v", err)
			}
		})
	}
}

type loopEntryBackend struct{ reportBackend }

func (*loopEntryBackend) EnterWorkflowState(_ context.Context, token, from, state string) error {
	if token == "token-a" {
		return &executor.ProgressReportError{Outcome: "refused", Err: errors.New("entry denied")}
	}
	return nil
}
func TestWorkflowStateWorkerKeepsPolling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var polls, fails atomic.Int64
	var completed atomic.Bool
	b := &loopEntryBackend{reportBackend: reportBackend{report: func(kind, token string) error {
		if token == "token-a" {
			if kind != "fail" {
				t.Errorf("unexpected first outcome %s", kind)
			}
			fails.Add(1)
		} else if kind == "complete" {
			completed.Store(true)
			cancel()
		}
		return nil
	}}}
	leaser := terminalLeaser(func(ctx context.Context) (*executor.TaskLease, error) {
		n := polls.Add(1)
		if n <= 2 {
			l := terminalLease()
			if n == 2 {
				l.TaskID = "item-b"
				l.LeaseToken = "token-b"
				l.Run = fixtureRun("token-b", l.LeaseGeneration)
			}
			return l, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	loop := newTestWorkerLoop(leaser, b, nil, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	if err := loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if fails.Load() != 1 || !completed.Load() || polls.Load() < 2 {
		t.Fatalf("worker failed to continue: fails=%d completed=%v polls=%d", fails.Load(), completed.Load(), polls.Load())
	}
}

func TestWorkflowStateHiddenGateAndRetryEntry(t *testing.T) {
	b := &entryOrderBackend{}
	engine := &wfMockEngine{}
	calls := 0
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		calls++
		if len(b.entries) == 0 || b.entries[len(b.entries)-1] != "checking" {
			t.Errorf("gate evaluated without checking entry: %v", b.entries)
		}
		if calls == 1 {
			return rejectResult("quality", "revise"), nil
		}
		return approveResult("quality"), nil
	}}
	runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	lease := terminalLease()
	lease.Workflow.StartState = "working"
	lease.Workflow.TargetState = "done"
	lease.Contract.RevisionBudget = 2
	lease.Workflow.ProcessYAML = `process: {name: entries}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checking}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checking]}
 - {from: checking, to: [done, working]}
gates:
 quality: {}
gate_bindings:
 - {transition: {from: checking, to: done}, gate: quality}
`
	if err := runner.RunWorkflow(context.Background(), lease); err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.entries, ",") != "working,checking,working,checking,done" {
		t.Errorf("entry ordering/retry = %v", b.entries)
	}
	wantEdges := [][2]string{{"", "working"}, {"working", "checking"}, {"checking", "working"}, {"working", "checking"}, {"checking", "done"}}
	if !reflect.DeepEqual(b.edges, wantEdges) {
		t.Errorf("traversed edges=%v want %v", b.edges, wantEdges)
	}
	if engine.executeCalls != 2 {
		t.Errorf("executions=%d want retry", engine.executeCalls)
	}
}
