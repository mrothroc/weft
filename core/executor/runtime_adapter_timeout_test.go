package executor

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
)

type expiredSuccessEngine struct{}

func (expiredSuccessEngine) Execute(ctx context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	<-ctx.Done()
	return gate.StageOutput{Data: "late"}, nil
}
func TestRunExpiredAttemptCannotComplete(t *testing.T) {
	lease := newTestLease()
	lease.Contract.ExecutionTimeout = time.Millisecond
	lease.Contract.GateNames = nil
	source := &stubTaskSource{}
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, expiredSuccessEngine{}, &stubGateRunner{}, source)
	err := rt.Run(t.Context())
	if !errors.Is(err, ErrExecutionTimeout) || source.completed || source.escalated || source.failReason != ExecutionTimeoutReason {
		t.Fatalf("late completion: err=%v complete=%v escalation=%v reason=%q", err, source.completed, source.escalated, source.failReason)
	}
}

func TestRuntimeRetryUsesEffectiveExecutionTimeout(t *testing.T) {
	lease := newTestLease()
	lease.Contract.ExecutionTimeout = 300 * time.Millisecond
	lease.StageExecution = &StageExecution{}
	if err := json.Unmarshal([]byte(`{"ExecutionTimeout":20000000}`), lease.StageExecution); err != nil {
		t.Fatal(err)
	}
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, expiredSuccessEngine{}, &stubGateRunner{}, &stubTaskSource{})
	rt.transientRetryMax = 1
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	calls := 0
	_, err := rt.retryTransient(t.Context(), errors.New("529 overloaded"), gate.StageOutput{}, func(ctx context.Context) (gate.StageOutput, error) {
		calls++
		// The production execFn launches through ExecuteObserved, which starts
		// the retry's timer at the engine launch; this stand-in launches here.
		armExecutionAttempt(ctx)
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 50*time.Millisecond {
			t.Errorf("retry inherited wrong deadline: %v present=%v", deadline, ok)
		}
		<-ctx.Done()
		return gate.StageOutput{Data: "late success"}, nil
	})
	if !errors.Is(err, errRetryAttemptExecutionTimeout) || calls != 1 {
		t.Fatalf("expired retry completed: err=%v calls=%d", err, calls)
	}
}
