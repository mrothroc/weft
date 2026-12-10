package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type completionBackend struct {
	wfMockBackend
	results map[string]executor.RunResult
}

func (b *completionBackend) Complete(_ context.Context, token string, result executor.RunResult) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.results == nil {
		b.results = make(map[string]executor.RunResult)
	}
	b.results[token] = result
	return nil
}
func completionFields(t *testing.T, result executor.RunResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct{ Completion map[string]any }
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Completion == nil {
		t.Fatalf("completion metadata absent: %s", raw)
	}
	return decoded.Completion
}
func TestWorkflowCompletionAccounting(t *testing.T) {
	for _, tc := range []struct {
		name                                                  string
		auto, reject, timeout, unavailable, noGates, multiple bool
		rows, revisions                                       int
	}{
		{name: "passed", rows: 1}, {name: "work_revision", reject: true, rows: 2, revisions: 1},
		{name: "auto_revision", auto: true, reject: true, rows: 2, revisions: 1},
		{name: "timeout", timeout: true, rows: 1}, {name: "unavailable", unavailable: true, rows: 2},
		{name: "no_gates", noGates: true},
		{name: "multiple_gates_revision", reject: true, multiple: true, rows: 4, revisions: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &completionBackend{}
			eng := &wfMockEngine{}
			calls := 0
			g := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				calls++
				if tc.timeout && calls == 1 {
					return nil, context.DeadlineExceeded
				}
				if tc.unavailable && names[0] == "remote_check" {
					return nil, &gate.EvaluationError{Reason: "transport_failure"}
				}
				if tc.reject && ((!tc.multiple && calls == 1) || (tc.multiple && calls == 2)) {
					return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "format", Description: "fix format"}}}, nil
				}
				return approveResult(names[0]), nil
			}}
			w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return eng, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, g)
			w.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
			yaml := unavailableProcess + "   on_unavailable: pass\n"
			if tc.auto {
				yaml = `process: {name: automatic}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: revising, executor_action: execute}
 - {name: bridge}
 - {name: inspect}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [bridge]}
 - {from: bridge, to: [inspect]}
 - {from: revising, to: [inspect]}
 - {from: inspect, to: [done, revising]}
gate_bindings:
 - transition: {from: inspect, to: done}
   gate: remote_check
   auto: true
`
			}
			if tc.multiple || tc.unavailable {
				yaml += " - transition: {from: working, to: checked}\n   gate: second_check\n"
			}
			if tc.noGates {
				yaml = strings.Split(yaml, "gate_bindings:")[0]
			}
			lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", LeaseToken: "lease", TaskSpec: []byte(`{}`), Contract: executor.TaskContract{RevisionBudget: 2}, Workflow: &executor.WorkflowSpec{ProcessYAML: yaml}}
			if err := w.RunWorkflow(context.Background(), lease); err != nil {
				t.Fatal(err)
			}
			result := backend.results["lease"]
			fields := completionFields(t, result)
			if fields["gate_evaluations"] != float64(tc.rows) || fields["revisions"] != float64(tc.revisions) || fields["scope"] != "current_run" {
				t.Fatalf("completion=%v, want rows=%d revisions=%d", fields, tc.rows, tc.revisions)
			}
			if len(backend.auditRecords) != tc.rows || eng.executeCalls != 1+tc.revisions {
				t.Fatalf("audit=%d executions=%d", len(backend.auditRecords), eng.executeCalls)
			}
			wantCalls := tc.rows
			if tc.timeout {
				wantCalls++
			}
			if calls != wantCalls {
				t.Errorf("gate calls=%d, want %d", calls, wantCalls)
			}
			if _, ok := fields["disposition"]; ok {
				t.Fatal("workflow fabricated disposition")
			}
			if result.Metrics != (executor.ExecutionMetrics{}) || result.RevisionCount != tc.revisions {
				t.Fatal("workflow polluted legacy metrics")
			}
		})
	}
}
func TestWorkflowCompletionIsolation(t *testing.T) {
	backend := &completionBackend{}
	eng := &wfMockEngine{}
	gates := &wfMockGateRunner{}
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return eng, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	for _, parallel := range []bool{false, true} {
		entered, release := make(chan struct{}, 2), make(chan struct{})
		gates.fn = func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
			if parallel {
				entered <- struct{}{}
				<-release
			}
			return approveResult(names[0]), nil
		}
		var wg sync.WaitGroup
		for _, id := range []string{"one", "two"} {
			wg.Add(1)
			run := func() {
				defer wg.Done()
				lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: id, LeaseToken: id, TaskSpec: []byte(`{}`), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess}}
				if err := w.RunWorkflow(context.Background(), lease); err != nil {
					t.Error(err)
				}
			}
			if parallel {
				go run()
			} else {
				run()
			}
		}
		if parallel {
			<-entered
			<-entered
			close(release)
		}
		wg.Wait()
		for _, result := range backend.results {
			if fields := completionFields(t, result); fields["gate_evaluations"] != float64(1) || fields["revisions"] != float64(0) {
				t.Fatalf("cross-run counts: %v", fields)
			}
		}
	}
}

type observingCompletionBackend struct {
	wfMockBackend
	observe  func()
	writeErr error
}

func (b *observingCompletionBackend) RecordGateEvaluation(context.Context, executor.GateEvaluationRecord) error {
	b.observe()
	return b.writeErr
}
func TestCompletionCountsAcknowledgedRecords(t *testing.T) {
	for _, outcome := range []string{"passed", "rejected", "unavailable", "error"} {
		for _, mode := range []string{"ack", "missing", "write_failure"} {
			t.Run(outcome+"/"+mode, func(t *testing.T) {
				state := &workflowCompletion{}
				b := &observingCompletionBackend{observe: func() {
					if state.gateEvaluations != 0 {
						t.Errorf("count before acknowledgement=%d, want 0", state.gateEvaluations)
					}
				}}
				if mode == "write_failure" {
					b.writeErr = errors.New("write refused")
				}
				var reporter executor.TaskSource = b
				if mode == "missing" {
					reporter = struct{ executor.TaskSource }{b}
				}
				w := NewWorkflowRunner(reporter, nil, nil, nil)
				w.completion = state
				err := w.recordEvaluation(context.Background(), executor.GateEvaluationRecord{TaskID: "task", Outcome: outcome}, nil)
				want := 0
				if mode == "ack" {
					want = 1
					if err != nil {
						t.Fatal(err)
					}
				} else {
					var recovery *executor.GateEvaluationRecoveryError
					if !errors.As(err, &recovery) {
						t.Fatalf("want audit recovery error: %v", err)
					}
				}
				if state.gateEvaluations != want {
					t.Fatalf("acknowledged count=%d, want %d", state.gateEvaluations, want)
				}
			})
		}
	}
}
