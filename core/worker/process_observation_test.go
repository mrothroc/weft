package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type processObservationEngineFunc func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error)

func (f processObservationEngineFunc) Execute(c context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
	return f(c, l, w)
}

func TestWorkflowProcessObservationSequences(t *testing.T) {
	for _, projected := range []bool{false, true} {
		for _, mode := range []string{"initial", "ungated", "internal_transient", "gate_revision", "preparation_failure"} {
			for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded} {
				t.Run(fmt.Sprintf("projected=%v/%s/%s", projected, mode, sentinel), func(t *testing.T) {
					raw := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: sentinel}
					var proof error = raw
					if projected {
						proof = executor.ProcessObservationFailure(raw)
					}
					calls, steps, gateCalls := 0, 0, 0
					engine := processObservationEngineFunc(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
						calls++
						if mode == "gate_revision" && calls == 1 {
							return gate.StageOutput{Data: "prior output"}, nil
						}
						if mode == "internal_transient" {
							// A composite engine may retry internally; WorkflowRunner has no HTTP retry policy.
							for _, err := range []error{errors.New("429 overloaded"), proof} {
								steps++
								if !executor.IsTransientError(err, "429 overloaded") {
									return gate.StageOutput{}, err
								}
							}
							steps++
							return gate.StageOutput{}, errors.New("forbidden third child execution")
						}
						return gate.StageOutput{}, proof
					})
					gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
						gateCalls++
						return rejectResult("inspect", "revise"), nil
					}}
					backend := &wfMockBackend{}
					prov := &wfMockProvisioner{rootDir: t.TempDir()}
					runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates)
					preparation := errors.New("fixture dehydrate failure")
					if mode == "preparation_failure" {
						runner.SetDehydrator(&mockDehydrator{err: preparation})
					}
					lease := newTestLease("fixture", "work", "done")
					lease.Workflow.ProcessYAML = executionTimeoutGatedProcessYAML
					if mode == "ungated" {
						lease.Workflow.ProcessYAML = executionTimeoutUngatedProcessYAML
					}
					err := runner.RunWorkflow(t.Context(), &lease)
					wantCalls, wantGates := 1, 0
					if mode == "gate_revision" {
						wantCalls = 2
						wantGates = 1
					}
					if calls != wantCalls || gateCalls != wantGates || len(backend.failCalls) != 0 || len(backend.completeCalls) != 0 || prov.cleanedUp != 0 || !errors.Is(err, raw) {
						t.Fatalf("calls=%d gates=%d reports=%+v cleanup=%d err=%v", calls, gateCalls, backend, prov.cleanedUp, err)
					}
					if mode == "internal_transient" && steps != 2 {
						t.Errorf("child steps=%d want 2", steps)
					}
					if mode == "preparation_failure" {
						var recovery *executor.WorkspaceResultRecoveryError
						if !errors.As(err, &recovery) || !errors.Is(err, preparation) || len(backend.escalateCalls) != 0 {
							t.Fatalf("preparation hold/cause lost: %v", err)
						}
					} else {
						if len(backend.escalateCalls) != 1 {
							t.Fatalf("escalations=%d err=%v", len(backend.escalateCalls), err)
						}
						diagnostic := backend.escalateCalls[0].event.Diagnostic
						if diagnostic == nil || !strings.Contains(diagnostic.Message, "scope=observed_process_tree") {
							t.Fatal(diagnostic)
						}
					}
				})
			}
		}
	}
}

func TestWorkflowProcessObservationDoesNotAddTransientRetry(t *testing.T) {
	engine := &wfMockEngine{err: errors.New("429 overloaded")}
	backend := &wfMockBackend{}
	prov := &wfMockProvisioner{rootDir: t.TempDir()}
	gateCalls := 0
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		gateCalls++
		return approveResult("inspect"), nil
	}}
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates)
	lease := newTestLease("fixture", "work", "done")
	lease.Workflow.ProcessYAML = executionTimeoutGatedProcessYAML
	err := w.RunWorkflow(t.Context(), &lease)
	if err == nil || engine.executeCalls != 1 || gateCalls != 0 || len(backend.escalateCalls) != 0 || prov.cleanedUp != 0 {
		t.Fatalf("workflow acquired a transient retry policy: calls=%d gates=%d err=%v", engine.executeCalls, gateCalls, err)
	}
}
