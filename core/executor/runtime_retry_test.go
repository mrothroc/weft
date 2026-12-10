package executor

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func TestRetryTransient_ReportsInRangeProgress(t *testing.T) {
	var rejected *int
	var reported []int
	ts := &MockTaskSource{
		ProgressFn: func(_ context.Context, _ string, pct int, _ string) error {
			reported = append(reported, pct)
			if pct < 0 || pct > 100 {
				p := pct
				rejected = &p
				return fmt.Errorf("percentage must be 0-100, got %d", pct)
			}
			return nil
		},
	}
	execFn := func(ctx context.Context) (gate.StageOutput, error) {
		return gate.StageOutput{Data: "ok"}, nil
	}
	lease := TaskLease{LeaseToken: "tok", TaskID: "task", Contract: TaskContract{}}
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, &stubEngine{}, &sequenceGateRunner{}, ts)
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	_, err := rt.retryTransient(context.Background(), errors.New("529 overloaded"),
		gate.StageOutput{Data: ""}, execFn)
	if err != nil {
		t.Fatalf("retryTransient returned error: %v", err)
	}
	if rejected != nil {
		t.Fatalf("retry path emitted a rejected progress update: percentage=%d (must be 0-100)", *rejected)
	}
	if len(reported) == 0 {
		t.Fatal("expected at least one progress update on the retry path")
	}
	for _, p := range reported {
		if p < 0 || p > 100 {
			t.Fatalf("progress percentage %d out of range [0,100]", p)
		}
	}
}

// transientThenTimeoutEngine fails the first attempt with a transient error
// (so retryTransient engages) and blocks on every later attempt until its
// per-attempt timeout context expires, returning that context's error.
type transientThenTimeoutEngine struct {
	calls int
}

func (e *transientThenTimeoutEngine) Execute(ctx context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	e.calls++
	if e.calls == 1 {
		return gate.StageOutput{}, errors.New("529 overloaded")
	}
	<-ctx.Done()
	return gate.StageOutput{}, ctx.Err()
}

// A DeadlineExceeded raised by the per-attempt context that retryTransient
// creates must be classified as a contract execution timeout, not an engine
// crash. retryTransient's retry context is a child of the caller's context, so
// when it expires the caller's ctx.Err() is still nil; the runtime must not
// mistake the live parent for the absence of a timeout.
func TestRun_RetryTransientExecutionTimeoutIsNotEngineCrash(t *testing.T) {
	lease := newTestLease()
	lease.Contract.ExecutionTimeout = 50 * time.Millisecond

	ts := &stubTaskSource{}
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, &transientThenTimeoutEngine{}, &stubGateRunner{}, ts)
	rt.transientRetryMax = 1
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

	captureLogs(t)
	err := rt.Run(context.Background())
	if err == nil {
		t.Fatal("expected a non-nil error for a retry-attempt execution timeout")
	}
	var timeoutErr *ExecutionTimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Errorf("expected *ExecutionTimeoutError from a retried execution timeout, got %T: %v", err, err)
	}
	if !ts.failed || ts.failReason != "EXECUTION_TIMEOUT" {
		t.Errorf("expected Fail with reason EXECUTION_TIMEOUT, got failed=%v reason=%q", ts.failed, ts.failReason)
	}
	if ts.escalated {
		reason := ""
		if ts.lastEscalation != nil {
			reason = ts.lastEscalation.Reason
		}
		t.Errorf("a retried execution timeout must not escalate; got reason %q", reason)
	}
}
