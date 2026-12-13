package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type environmentBackend struct {
	wfMockBackend
	reasons []string
}

func (b *environmentBackend) Fail(_ context.Context, _, reason string) error {
	b.reasons = append(b.reasons, reason)
	return nil
}

func TestEnvironmentProblemWorkflow(t *testing.T) {
	engine := &wfMockEngine{err: fmt.Errorf("wrapped: %w", &executor.EnvironmentProblemError{Problem: executor.EnvironmentProblem{Kind: "tool_failure", Detail: "output absent"}})}
	backend := &environmentBackend{}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("gate executed")
		return nil, nil
	}}
	runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	lease := newTestLease("software-engineering", "needs_design", "completed")
	err := runner.RunWorkflow(t.Context(), &lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || handled.Reason != "ENVIRONMENT_PROBLEM" || len(backend.reasons) != 1 || backend.reasons[0] != "ENVIRONMENT_PROBLEM/v1 tool_failure output absent" || len(backend.escalateCalls)+len(backend.completeCalls) != 0 || engine.executeCalls != 1 {
		t.Fatalf("attempts=%d reasons=%q outcome=%v", engine.executeCalls, backend.reasons, err)
	}
}
