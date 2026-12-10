package worker

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
)

// Deliberately exposes only these capabilities, even when the wrapped backend records.
type withoutAudit struct {
	executor.TaskSource
	executor.WorkflowStateReporter
}

type auditRecoveryBackend struct {
	wfMockBackend
	records           []executor.GateEvaluationRecord
	writeErr          error
	commitBeforeError bool
	failErr           error
	writes            int
	reasons           []string
	order             []string
	state, claim      string
	atGateState       string
	entries           int
	atGateEntries     int
}

func (b *auditRecoveryBackend) RecordGateEvaluation(_ context.Context, r executor.GateEvaluationRecord) error {
	b.writes++
	b.order = append(b.order, "record")
	if b.writeErr != nil {
		if b.commitBeforeError {
			b.records = append(b.records, r)
		}
		return b.writeErr
	}
	b.records = append(b.records, r)
	return nil
}
func (b *auditRecoveryBackend) EnterWorkflowState(_ context.Context, _, _, state string) error {
	b.state = state
	b.entries++
	return nil
}
func (b *auditRecoveryBackend) Fail(ctx context.Context, token, reason string) error {
	b.order = append(b.order, "fail")
	b.reasons = append(b.reasons, reason)
	if b.failErr != nil {
		_ = b.wfMockBackend.Fail(ctx, token, reason)
		return b.failErr
	}
	b.state = "failed"
	b.claim = ""
	return b.wfMockBackend.Fail(ctx, token, reason)
}
func (b *auditRecoveryBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	b.state = "complete"
	b.claim = ""
	return b.wfMockBackend.Complete(ctx, token, result)
}
func (b *auditRecoveryBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	b.state = "paused"
	return b.wfMockBackend.Escalate(ctx, token, event)
}
func auditWorkflow(auto bool) string {
	if !auto {
		return unavailableProcess
	}
	return `process: {name: audit-auto}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: bridge}
 - {name: inspect}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [bridge]}
 - {from: bridge, to: [inspect]}
 - {from: inspect, to: [done]}
gate_bindings:
 - transition: {from: inspect, to: done}
   gate: remote_check
   auto: true
`
}
func auditLoop(t *testing.T, auto bool, b *auditRecoveryBackend, reporter executor.TaskSource, outcome string, cause error) (*WorkerLoop, *executor.TaskLease, *wfMockProvisioner, *cpMockCheckpointStore, *wfMockGateRunner) {
	t.Helper()
	p := &wfMockProvisioner{rootDir: t.TempDir()}
	g := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		b.atGateState = b.state
		b.atGateEntries = b.entries
		if cause != nil {
			return nil, cause
		}
		if outcome == "unavailable" {
			return nil, &gate.EvaluationError{Reason: "provider_unavailable"}
		}
		if outcome == "passed" {
			return approveResult(names[0]), nil
		}
		return &gate.RunResult{}, nil
	}}
	w := newTestWorkerLoop(nil, reporter, nil, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, g, WorkerIdentity{WorkerID: "audit-worker"}, 1, 0, 0)
	lease := &executor.TaskLease{Run: fixtureRun("token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "audit-task", LeaseToken: "token", RequiredEngine: "engine", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: auditWorkflow(auto)}}
	lease.Contract.Model = "model"
	cp := newCPMockCheckpointStore()
	cp.checkpoints[lease.TaskID] = &executor.GateCheckpoint{LeaseGeneration: "1", ExecutionID: "resume-execution", TaskID: lease.TaskID}
	w.SetCheckpointStore(cp)
	return w, lease, p, cp, g
}
func malformedAuditError() error {
	return &transport.ProtocolError{Code: "INVALID_PARAMS", Message: "script_path is required", Details: map[string]any{"error_kind": "malformed_evidence"}}
}

func TestWorkflowAuditRecovery(t *testing.T) {
	for _, auto := range []bool{false, true} {
		for _, outcome := range []string{"passed", "rejected", "unavailable", "error"} {
			for _, missing := range []bool{true, false} {
				t.Run(fmt.Sprintf("auto=%v/%s/missing=%v", auto, outcome, missing), func(t *testing.T) {
					b := &auditRecoveryBackend{claim: "owner", writeErr: errors.New("audit denied")}
					var reporter executor.TaskSource = b
					if missing {
						reporter = withoutAudit{TaskSource: b, WorkflowStateReporter: b}
					}
					var cause error
					if outcome == "error" {
						cause = malformedAuditError()
					}
					w, lease, p, cp, g := auditLoop(t, auto, b, reporter, outcome, cause)
					old := *cp.get(lease.TaskID)
					err := w.runTask(context.Background(), lease)
					var recovery *executor.GateEvaluationRecoveryError
					if !errors.As(err, &recovery) {
						t.Errorf("want GateEvaluationRecoveryError, got %T: %v", err, err)
					}
					if !missing && !errors.Is(err, b.writeErr) {
						t.Errorf("lost recorder cause: %v", err)
					}
					if len(b.failCalls)+len(b.completeCalls)+len(b.escalateCalls) != 0 || p.cleanedUp != 0 {
						t.Errorf("audit failure continued: fail=%d complete=%d escalate=%d cleanup=%d", len(b.failCalls), len(b.completeCalls), len(b.escalateCalls), p.cleanedUp)
					}
					if b.state != b.atGateState || b.claim != "owner" || b.entries != b.atGateEntries || len(g.calls) != 1 {
						t.Errorf("continued after gate: state=%s gate=%s claim=%s entries=%d/%d calls=%d", b.state, b.atGateState, b.claim, b.entries, b.atGateEntries, len(g.calls))
					}
					if cp.saveCount != 0 || cp.deleteCount != 0 || !reflect.DeepEqual(cp.get(lease.TaskID), &old) {
						t.Errorf("checkpoint changed: saves=%d deletes=%d checkpoint=%+v", cp.saveCount, cp.deleteCount, cp.get(lease.TaskID))
					}
					wantWrites := 1
					if missing {
						wantWrites = 0
					}
					if b.writes != wantWrites {
						t.Errorf("writes=%d want %d", b.writes, wantWrites)
					}
				})
			}
		}
	}
}

func TestWorkflowAuditWrappedProgressRecovery(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			b := &auditRecoveryBackend{claim: "owner", writeErr: &executor.ProgressReportError{}}
			w, lease, p, cp, _ := auditLoop(t, auto, b, b, "passed", nil)
			delete(cp.checkpoints, lease.TaskID)
			err := w.runTask(context.Background(), lease)
			var recovery *executor.GateEvaluationRecoveryError
			if !errors.As(err, &recovery) || len(b.failCalls) != 0 || p.cleanedUp != 0 || cp.saveCount != 0 || cp.deleteCount != 0 {
				t.Fatalf("recovery lost: err=%v fail=%d cleanup=%d saves=%d deletes=%d", err, len(b.failCalls), p.cleanedUp, cp.saveCount, cp.deleteCount)
			}
		})
	}
}

func TestWorkflowAuditAcknowledged(t *testing.T) {
	for _, auto := range []bool{false, true} {
		for _, outcome := range []string{"passed", "rejected", "unavailable", "error"} {
			t.Run(fmt.Sprintf("auto=%v/%s", auto, outcome), func(t *testing.T) {
				b := &auditRecoveryBackend{claim: "owner"}
				var cause error
				if outcome == "error" {
					cause = malformedAuditError()
				}
				w, lease, _, _, _ := auditLoop(t, auto, b, b, outcome, cause)
				err := w.runTask(context.Background(), lease)
				var recovery *executor.GateEvaluationRecoveryError
				if errors.As(err, &recovery) || len(b.records) != 1 || b.records[0].Outcome != outcome {
					t.Fatalf("acknowledged audit: err=%v records=%v", err, b.records)
				}
				if len(b.failCalls)+len(b.completeCalls)+len(b.escalateCalls) != 1 {
					t.Fatalf("terminal reports: fail=%d complete=%d escalate=%d", len(b.failCalls), len(b.completeCalls), len(b.escalateCalls))
				}
				if outcome == "passed" && (err != nil || len(b.completeCalls) != 1) {
					t.Fatalf("passed: %v", err)
				}
			})
		}
	}
}

func TestWorkflowAuditUnconfirmedCommit(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			b := &auditRecoveryBackend{claim: "owner", writeErr: errors.New("ack lost"), commitBeforeError: true}
			w, lease, p, cp, _ := auditLoop(t, auto, b, b, "error", malformedAuditError())
			err := w.runTask(context.Background(), lease)
			var recovery *executor.GateEvaluationRecoveryError
			if !errors.As(err, &recovery) || !errors.Is(err, b.writeErr) || b.writes != 1 || len(b.records) != 1 || len(b.failCalls)+len(b.completeCalls)+len(b.escalateCalls) != 0 || b.claim != "owner" || b.state != b.atGateState || p.cleanedUp != 0 || cp.deleteCount != 0 || cp.get(lease.TaskID) == nil {
				t.Fatalf("unconfirmed commit continued: err=%v records=%v order=%v cleanup=%d", err, b.records, b.order, p.cleanedUp)
			}
		})
	}
}
func TestWorkflowGateErrorFailRefused(t *testing.T) {
	b := &auditRecoveryBackend{claim: "owner", failErr: errors.New("terminal fail refused")}
	w, lease, p, cp, _ := auditLoop(t, false, b, b, "error", malformedAuditError())
	err := w.runTask(context.Background(), lease)
	var refusal *executor.TerminalReportError
	if !errors.As(err, &refusal) || !errors.Is(err, b.failErr) || len(b.records) != 1 || len(b.failCalls) != 1 || len(b.escalateCalls) != 0 || cp.deleteCount != 0 || cp.get(lease.TaskID) == nil || p.cleanedUp != 0 {
		t.Fatalf("changed fallback refusal: err=%v order=%v cleanup=%d deletes=%d", err, b.order, p.cleanedUp, cp.deleteCount)
	}
}
