package worker

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type confirmedLossBackend struct {
	wfMockBackend
	lose func()
}

func (b *confirmedLossBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	err := b.wfMockBackend.Complete(ctx, token, result)
	if err == nil {
		b.lose()
	}
	return err
}
func (b *confirmedLossBackend) Fail(ctx context.Context, token, reason string) error {
	err := b.wfMockBackend.Fail(ctx, token, reason)
	if err == nil {
		b.lose()
	}
	return err
}
func (b *confirmedLossBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	err := b.wfMockBackend.Escalate(ctx, token, event)
	if err == nil {
		b.lose()
	}
	return err
}
func (b *confirmedLossBackend) RecordGateEvaluation(context.Context, executor.GateEvaluationRecord) error {
	return nil
}
func TestWorkflowConfirmedTerminalPrecedesLateLoss(t *testing.T) {
	for _, path := range []string{"complete", "fail", "timeout", "human", "budget", "unavailable"} {
		t.Run(path, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			b := &confirmedLossBackend{lose: func() { cancel(&executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}}) }}
			lease := newTerminalKindLease(terminalKindSuccessProcessYAML, "")
			if path == "fail" {
				lease = newTerminalKindLease(terminalKindProcessYAML, "")
			}
			var engine executor.RuntimeEngine = &wfMockEngine{}
			if path == "timeout" {
				timed := executionTimeoutLease(executionTimeoutUngatedProcessYAML, "execution-timeout-ungated", "work", "done")
				lease = &timed
				lease.Contract.ExecutionTimeout = time.Millisecond
				engine = &executionTimeoutEngine{}
			}
			prov := &wfMockProvisioner{rootDir: t.TempDir()}
			gates := &wfMockGateRunner{}
			if path == "human" || path == "budget" || path == "unavailable" {
				lease.Workflow = &executor.WorkflowSpec{ProcessYAML: unavailableProcess}
				lease.Contract.RevisionBudget = 0
				gates.fn = func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
					if path == "unavailable" {
						return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("unavailable")}
					}
					result := &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "quality"}}}
					if path == "human" {
						result.Annotations = []any{"HUMAN_DECISION"}
					}
					return result, nil
				}
			}
			runner := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates)
			runner.SetRetryPolicyProvider(NewFakeActionClassProvider())
			err := runner.RunWorkflow(ctx, lease)
			if !errors.Is(context.Cause(ctx), executor.ErrLeaseLost) {
				t.Fatal("late loss was not injected")
			}
			switch path {
			case "complete":
				if err != nil {
					t.Fatalf("workflow confirmed completion overwritten by late loss: %v", err)
				}
			case "timeout":
				if !errors.Is(err, executor.ErrExecutionTimeout) || errors.Is(err, executor.ErrLeaseLost) {
					t.Fatalf("workflow confirmed timeout overwritten by late loss: %v", err)
				}
			default:
				var handled *executor.HandledRunError
				if !errors.As(err, &handled) || errors.Is(err, executor.ErrLeaseLost) {
					t.Fatalf("workflow confirmed failure overwritten by late loss: %v", err)
				}
			}
			if prov.cleanedUp != 0 || len(b.completeCalls)+len(b.failCalls)+len(b.escalateCalls) != 1 {
				t.Fatalf("workflow late loss admitted repeated effects: cleanup=%d complete=%d fail=%d escalate=%d", prov.cleanedUp, len(b.completeCalls), len(b.failCalls), len(b.escalateCalls))
			}
		})
	}
}
