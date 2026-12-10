package worker

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type deadlineResultEngine struct{ continuity bool }

func (e deadlineResultEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	<-ctx.Done()
	if e.continuity {
		return gate.StageOutput{}, &executor.SessionContinuityError{Reason: "SESSION_RESUME_UNAVAILABLE"}
	}
	return gate.StageOutput{Data: "late success"}, nil
}
func TestWorkflowExecutionTimeoutPrecedesSessionContinuity(t *testing.T) { testExpiredAttempt(t, true) }
func TestWorkflowExpiredAttemptCannotComplete(t *testing.T)              { testExpiredAttempt(t, false) }
func testExpiredAttempt(t *testing.T, continuity bool) {
	t.Helper()
	for _, gated := range []bool{false, true} {
		t.Run(map[bool]string{false: "ungated", true: "gated"}[gated], func(t *testing.T) {
			backend := &executionTimeoutBackend{}
			runner := executionTimeoutRunner(backend, deadlineResultEngine{continuity}, &workerStubProvisioner{}, executionTimeoutGateRunner())
			raw, name := executionTimeoutUngatedProcessYAML, "execution-timeout-ungated"
			if gated {
				raw, name = executionTimeoutGatedProcessYAML, "execution-timeout-gated"
			}
			lease := executionTimeoutLease(raw, name, "work", "done")
			lease.Contract.ExecutionTimeout = 20 * time.Millisecond
			err := runner.RunWorkflow(t.Context(), &lease)
			if !errors.Is(err, executor.ErrExecutionTimeout) {
				t.Fatalf("expired attempt must report execution timeout, got %T: %v", err, err)
			}
			assertExecutionTimeoutFail(t, backend)
			assertNoCompletion(t, backend)
		})
	}
}
