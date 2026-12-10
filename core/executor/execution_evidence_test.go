package executor

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestExecutionEvidenceBoundAndFrozen(t *testing.T) {
	lease := TaskLease{
		TaskID: "task", ExecutionID: "provider-execution", LeaseToken: "lease", LeaseGeneration: "generation:007",
		Run: RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: LeaseRef{Token: "lease", Generation: "generation:007"}},
	}
	binding := LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: lease.Run.Lease}
	for _, name := range []string{"frozen", "wrong_grant"} {
		t.Run(name, func(t *testing.T) {
			count := uint32(2)
			evidence, err := BuildExecutionEvidence(binding, "engine", []ExecutionEvidenceInvocation{{StageID: "stage", InvocationID: "invocation", SuccessfulCompletions: &count}})
			if err != nil {
				t.Fatal(err)
			}
			if name == "wrong_grant" {
				evidence.ExecutionID = "other-execution"
			}
			calls := 0
			source := &MockTaskSource{CompleteFn: func(_ context.Context, _ string, result RunResult) error {
				calls++
				got := result.ExecutionEvidence
				if got.ExecutionID != binding.ExecutionID || got.RunID != binding.Run.RunID || got.LeaseGeneration != binding.Lease.Generation || *got.Invocations[0].SuccessfulCompletions != 2 {
					t.Errorf("prepared evidence was changed: %+v", got)
				}
				return nil
			}}
			request := Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true, ExecutionEvidence: evidence}}}
			f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: lease, Source: source})
			_, err = f.Prepare(t.Context(), request)
			if name == "wrong_grant" {
				var recovery *RunStateRecoveryError
				if !errors.As(err, &recovery) || calls != 0 {
					t.Fatalf("mismatched grant prepared or sent a report: %v, calls=%d", err, calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			count = 15
			if err := f.Finalize(t.Context(), request); err != nil || calls != 1 {
				t.Fatalf("delivery: calls=%d, err=%v", calls, err)
			}
		})
	}
}

func TestExecutionEvidenceDeadlineBeforeDispatch(t *testing.T) {
	binding := LeaseBinding{Run: RunBinding{RunID: "run"}, TaskID: "task", ExecutionID: "execution", Lease: LeaseRef{Token: "lease", Generation: "opaque"}}
	ctx := WithLeaseBinding(t.Context(), binding)
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	evidence, err := BuildExecutionEvidence(binding, "engine", []ExecutionEvidenceInvocation{{StageID: "work", InvocationID: "launch", SuccessfulCompletions: new(uint32)}})
	if err != nil {
		t.Fatal(err)
	}
	source := &MockTaskSource{CompleteFn: func(context.Context, string, RunResult) error {
		t.Error("expired terminal preparation dispatched Complete")
		return nil
	}}
	admission := terminalAdmissionFunc(func(context.Context, PreparedOutcome, time.Time) (TerminalDelivery, error) {
		return &finalizerTestDelivery{ctx: expired, publish: func(error) {}}, nil
	})
	finalizer := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: TaskLease{TaskID: binding.TaskID, LeaseToken: binding.Lease.Token}, Source: source, Admission: admission})
	request := Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{ExecutionEvidence: evidence}}}
	if err := finalizer.Finalize(ctx, request); !TerminalReportWasUnsubmitted(err) || finalizer.Receipt().Attempted {
		t.Fatalf("pre-dispatch budget exhaustion lost its disposition: %v, receipt=%+v", err, finalizer.Receipt())
	}
}
