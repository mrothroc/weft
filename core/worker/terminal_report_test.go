package worker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// reportBackend permits refusal of one submission without changing execution.
type reportBackend struct {
	wfMockBackend
	report func(kind, token string) error
}

func (b *reportBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	_ = b.wfMockBackend.Complete(ctx, token, result)
	return b.report("complete", token)
}
func (b *reportBackend) Fail(ctx context.Context, token, reason string) error {
	_ = b.wfMockBackend.Fail(ctx, token, reason)
	return b.report("fail", token)
}
func (b *reportBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	_ = b.wfMockBackend.Escalate(ctx, token, event)
	return b.report("escalate", token)
}
func (b *reportBackend) RecordGateEvaluation(context.Context, executor.GateEvaluationRecord) error {
	return nil
}

type lockedReportLogs struct {
	sync.Mutex
	bytes.Buffer
}

func (b *lockedReportLogs) Write(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.Write(p)
}
func (b *lockedReportLogs) text() string { b.Lock(); defer b.Unlock(); return b.String() }
func terminalLogs(t *testing.T) *lockedReportLogs {
	t.Helper()
	b := &lockedReportLogs{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(b, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return b
}

func assertTerminalError(t *testing.T, err error, kind string, cause error) {
	t.Helper()
	var report *executor.TerminalReportError
	if !errors.As(err, &report) || string(report.Report) != kind || !errors.Is(err, cause) {
		t.Errorf("expected typed %s refusal wrapping %v, got %T: %v", kind, cause, err, err)
	}
}
func assertHandled(t *testing.T, err error) {
	t.Helper()
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) {
		t.Errorf("expected handled non-success, got %T: %v", err, err)
	}
}
func assertKept(t *testing.T, store executor.CheckpointStore, id string) {
	t.Helper()
	ctx := context.Background()
	rows, e1 := store.ListCheckpoints(ctx)
	cp, e2 := store.LoadCheckpoint(ctx, id)
	found := false
	for _, row := range rows {
		if row.TaskID == id {
			found = true
		}
	}
	if e1 != nil || e2 != nil || !found || cp == nil {
		t.Errorf("operator List/Load lost retained checkpoint %s: %v %v", id, e1, e2)
		return
	}
	if !time.Now().Before(cp.ExpiresAt) {
		t.Error("retained checkpoint outside operator TTL")
	}
}

const terminalProcess = `
process: {name: pipeline}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: inspect
`

func terminalLease() *executor.TaskLease {
	return &executor.TaskLease{Run: fixtureRun("token-a", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-a", LeaseToken: "token-a", RequiredEngine: "engine", TaskSpec: []byte("{}"), Contract: executor.TaskContract{GateNames: []string{"inspect"}}, Workflow: &executor.WorkflowSpec{ProcessYAML: terminalProcess}}
}
func terminalCheckpoint(id, token, root string) executor.GateCheckpoint {
	return executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: id, LeaseToken: token, LeaseGeneration: "1", ExecutionID: id + "-execution", WorkspacePath: root, GateNames: []string{"inspect"}, StageOutputData: "evidence"})
}

func TestTerminalWorkflowReports(t *testing.T) {
	for _, path := range []string{"complete", "weak", "human", "mixed_continue", "mixed_budget", "budget", "state", "unavailable", "auto_unavailable"} {
		t.Run(path, func(t *testing.T) {
			for _, refused := range []bool{false, true} {
				name := "accepted"
				if refused {
					name = "refused"
				}
				t.Run(name, func(t *testing.T) {
					ctx := context.Background()
					logs := terminalLogs(t)
					cause := errors.New("refused submission")
					store := newResumeMockCheckpointStore()
					prov := &wfMockProvisioner{rootDir: t.TempDir()}
					lease := terminalLease()
					store.add(terminalCheckpoint(lease.TaskID, lease.LeaseToken, prov.rootDir))
					backend := &reportBackend{report: func(kind, token string) error {
						if store.count() != 1 {
							t.Errorf("checkpoint deleted before %s report", kind)
						}
						if kind == "complete" && strings.Contains(logs.text(), "workflow completed") {
							t.Error("success logged before Complete accepted")
						}
						if refused {
							return cause
						}
						return nil
					}}
					engine := &wfMockEngine{}
					gateCalls := 0
					gr := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
						gateCalls++
						switch path {
						case "unavailable", "auto_unavailable":
							return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("offline")}
						case "weak", "budget":
							return rejectResult(names[0], "rejected"), nil
						case "human", "mixed_continue", "mixed_budget":
							if gateCalls > 1 {
								return approveResult(names[0]), nil
							}
							violations := []gate.Violation{{Description: "choice required"}}
							annotations := []any{"HUMAN_DECISION"}
							if path != "human" {
								violations = append(violations, gate.Violation{Description: "fixable"})
								annotations = append(annotations, "AUTO_FIX")
							}
							return &gate.RunResult{Accepted: false, GateFamilyName: names[0], Violations: violations, Annotations: annotations}, nil
						}
						return approveResult(names[0]), nil
					}}
					runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gr)
					runner.SetCheckpointStore(store)
					runner.SetRetryPolicyProvider(NewFakeActionClassProvider())
					if path == "weak" {
						runner.SetOmegaQuerier(runWorkStageOmegaQuerier{omega: 1, stable: true})
					}
					if path == "mixed_continue" {
						lease.Contract.RevisionBudget = 2
					}
					if path == "state" {
						lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, escalation_handler: pause}\n - {name: finished, terminal: true, terminal_kind: success}", 1)
					}
					if path == "auto_unavailable" {
						lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "executor_action: execute", "executor_action: ''", 1) + "   auto: true\n"
					}
					err := runner.RunWorkflow(ctx, lease)
					kind := "escalate"
					if path == "complete" {
						kind = "complete"
					}
					if refused {
						assertTerminalError(t, err, kind, cause)
						assertKept(t, store, lease.TaskID)
						if store.deleteCount != 0 || prov.cleanedUp != 0 {
							t.Errorf("refused report cleanup: checkpoint=%d workspace=%d", store.deleteCount, prov.cleanedUp)
						}
						if strings.Contains(logs.text(), "workflow completed") {
							t.Error("refused report logged success")
						}
						if engine.executeCalls > 1 {
							t.Errorf("refusal continued revision: executions=%d", engine.executeCalls)
						}
					} else {
						if path == "complete" {
							if err != nil {
								t.Errorf("accepted completion: %v", err)
							}
						} else {
							assertHandled(t, err)
						}
						if store.count() != 0 || store.deleteCount != 1 {
							t.Errorf("accepted terminal checkpoint cleanup count=%d remaining=%d", store.deleteCount, store.count())
						}
						if path != "complete" && prov.cleanedUp != 0 {
							t.Error("accepted escalation must preserve workspace")
						}
					}
					if len(backend.failCalls) != 0 {
						t.Error("workflow submitted secondary Fail")
					}
					if path != "complete" && len(backend.escalateCalls) != 1 {
						t.Errorf("escalation count=%d", len(backend.escalateCalls))
					}
					if refused && path != "complete" && len(backend.completeCalls) != 0 {
						t.Error("refused escalation reached Complete")
					}
				})
			}
		})
	}
}

func isHandledOutcome(err error) bool {
	var handled *executor.HandledRunError
	return errors.As(err, &handled) && handled.Reason != ""
}
