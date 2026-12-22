package executor

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func TestExecutionAttemptContextZeroIsUncapped(t *testing.T) {
	ctx, release := ExecutionAttemptContext(context.Background(), 0)
	if release == nil {
		t.Fatal("release must never be nil")
	}
	defer release()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("a non-positive timeout must leave the context uncapped")
	}
}

func TestExecutionAttemptContextAppliesTheCap(t *testing.T) {
	ctx, release := ExecutionAttemptContext(context.Background(), 50*time.Millisecond)
	defer release()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected a deadline on the attempt context")
	}
	if remaining := time.Until(deadline); remaining <= 0 || remaining > 50*time.Millisecond {
		t.Fatalf("expected the deadline within (0, 50ms], got %s", remaining)
	}
}

func TestIsExecutionTimeout(t *testing.T) {
	t.Run("parent cancelled is not a contract timeout", func(t *testing.T) {
		parent, cancel := context.WithCancel(context.Background())
		attempt, release := ExecutionAttemptContext(parent, time.Hour)
		defer release()
		cancel()
		if IsExecutionTimeout(parent, attempt, context.Canceled) {
			t.Fatal("a cancelled parent must not be classified as a contract timeout")
		}
	})
	t.Run("parent deadline is not a contract timeout", func(t *testing.T) {
		parent, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		defer cancel()
		attempt, release := ExecutionAttemptContext(parent, time.Hour)
		defer release()
		<-attempt.Done()
		if IsExecutionTimeout(parent, attempt, attempt.Err()) {
			t.Fatal("a parent deadline inherited by the attempt must not be classified as a contract timeout")
		}
	})
	t.Run("attempt deadline fired is a contract timeout", func(t *testing.T) {
		attempt, release := ExecutionAttemptContext(context.Background(), 5*time.Millisecond)
		<-attempt.Done()
		release() // a fired deadline must survive the release
		if !IsExecutionTimeout(context.Background(), attempt, attempt.Err()) {
			t.Fatal("an attempt deadline with a live parent is a contract timeout")
		}
	})
	t.Run("engine-internal deadline with the cap unset is not a contract timeout", func(t *testing.T) {
		parent := context.Background()
		attempt, release := ExecutionAttemptContext(parent, 0)
		defer release()
		if IsExecutionTimeout(parent, attempt, fmt.Errorf("engine call: %w", context.DeadlineExceeded)) {
			t.Fatal("an engine's own DeadlineExceeded on an uncapped attempt must not be classified as a contract timeout")
		}
	})
	t.Run("engine-internal deadline with the cap set is not a contract timeout", func(t *testing.T) {
		parent := context.Background()
		attempt, release := ExecutionAttemptContext(parent, time.Hour)
		defer release()
		if IsExecutionTimeout(parent, attempt, fmt.Errorf("engine call: %w", context.DeadlineExceeded)) {
			t.Fatal("an engine's own DeadlineExceeded before the cap fired must not be classified as a contract timeout")
		}
	})
	t.Run("nil is not a timeout", func(t *testing.T) {
		attempt, release := ExecutionAttemptContext(context.Background(), time.Nanosecond)
		defer release()
		<-attempt.Done()
		if IsExecutionTimeout(context.Background(), attempt, nil) {
			t.Fatal("nil must not be classified as a contract timeout")
		}
	})
}

// executionTimeoutStubSource implements only Fail: ReportExecutionTimeout must
// need nothing more than ExecutionTimeoutReporter.
type executionTimeoutStubSource struct {
	failReasons []string
	failErr     error
}

func (s *executionTimeoutStubSource) Fail(ctx context.Context, _, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.failReasons = append(s.failReasons, reason)
	return s.failErr
}

func TestReportExecutionTimeout(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		source := &executionTimeoutStubSource{}
		err := ReportExecutionTimeout(context.Background(), source, "token", 3*time.Second)
		if len(source.failReasons) != 1 || source.failReasons[0] != ExecutionTimeoutReason {
			t.Fatalf("expected one Fail with reason %q, got %v", ExecutionTimeoutReason, source.failReasons)
		}
		var timeoutErr *ExecutionTimeoutError
		if !errors.As(err, &timeoutErr) {
			t.Fatalf("expected *ExecutionTimeoutError, got %v", err)
		}
		if timeoutErr.Timeout != 3*time.Second {
			t.Fatalf("expected the contract cap carried on the error, got %s", timeoutErr.Timeout)
		}
		if !errors.Is(err, ErrExecutionTimeout) {
			t.Fatalf("expected errors.Is(err, ErrExecutionTimeout), got %v", err)
		}
	})
	t.Run("cancelled caller context still reports", func(t *testing.T) {
		source := &executionTimeoutStubSource{}
		caller, cancel := context.WithCancel(context.Background())
		cancel()
		err := ReportExecutionTimeout(caller, source, "token", time.Second)
		if len(source.failReasons) != 1 {
			t.Fatalf("expected the Fail to be submitted on a detached context, got %v", source.failReasons)
		}
		if !errors.Is(err, ErrExecutionTimeout) {
			t.Fatalf("expected errors.Is(err, ErrExecutionTimeout), got %v", err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		cause := errors.New("refused")
		source := &executionTimeoutStubSource{failErr: cause}
		err := ReportExecutionTimeout(context.Background(), source, "token", time.Second)
		var refusal *TerminalReportError
		if !errors.As(err, &refusal) {
			t.Fatalf("expected *TerminalReportError, got %v", err)
		}
		if refusal.Report != TerminalReportFail {
			t.Fatalf("expected report kind %q, got %q", TerminalReportFail, refusal.Report)
		}
	})
}

// internalDeadlineEngine fails with its OWN deadline error, immediately: the
// contract cap never fired, so this is an engine failure. failFirst makes the
// first call a transient error so the retried attempt is the one classified.
type internalDeadlineEngine struct {
	failFirst bool
	calls     int
}

func (e *internalDeadlineEngine) Execute(context.Context, TaskLease, *Workspace) (gate.StageOutput, error) {
	e.calls++
	if e.failFirst && e.calls == 1 {
		return gate.StageOutput{}, errors.New("529 overloaded")
	}
	return gate.StageOutput{}, fmt.Errorf("engine upstream call: %w", context.DeadlineExceeded)
}

func TestRun_EngineInternalDeadlineIsNotExecutionTimeout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cap       time.Duration
		failFirst bool
	}{
		{"cap unset", 0, false},
		{"cap set", time.Hour, false},
		{"cap set, retried attempt", time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := newTestLease()
			lease.Contract.ExecutionTimeout = tc.cap

			ts := &stubTaskSource{}
			rt := NewRunnerRuntime(lease, &stubProvisioner{}, &internalDeadlineEngine{failFirst: tc.failFirst}, &stubGateRunner{}, ts)
			rt.transientRetryMax = 1
			rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }

			captureLogs(t)
			err := rt.Run(context.Background())
			if errors.Is(err, ErrExecutionTimeout) {
				t.Fatalf("an engine-internal deadline was classified as a contract execution timeout: %v", err)
			}
			if ts.failReason == ExecutionTimeoutReason {
				t.Fatalf("an engine-internal deadline was reported as Fail %q", ExecutionTimeoutReason)
			}
		})
	}
}

func TestIsExecutionTimeoutNilParent(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("nil timeout parent panicked: %v", p)
		}
	}()
	//nolint:staticcheck // SA1012: deliberately exercise the malformed nil-parent input.
	if IsExecutionTimeout(nil, context.Background(), context.DeadlineExceeded) {
		t.Fatal("nil timeout parent accepted")
	}
}

type timeoutUnsubmitted struct{ *LeaseLostError }

func (e *timeoutUnsubmitted) TerminalReportUnsubmitted() bool { return true }
func TestTimeoutReportPreservesTerminalClassification(t *testing.T) {
	terminal := &TerminalReportError{Report: TerminalReportFail, Err: errors.New("refused")}
	unsubmitted := &timeoutUnsubmitted{&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}}
	for _, want := range []error{terminal, unsubmitted} {
		source := &executionTimeoutStubSource{failErr: want}
		got := ReportExecutionTimeout(context.Background(), source, "token", time.Second)
		if got != want {
			t.Errorf("timeout report rewrapped terminal classification: got=%v want=%v", got, want)
		}
	}
}

func TestReportExecutionTimeoutCancelsContextOnPanic(t *testing.T) {
	var captured context.Context
	source := &MockTaskSource{FailFn: func(ctx context.Context, _, _ string) error { captured = ctx; panic("reporter panic") }}
	func() {
		defer func() {
			if got := recover(); got != "reporter panic" {
				t.Errorf("panic changed: %v", got)
			}
		}()
		_ = ReportExecutionTimeout(context.Background(), source, "token", time.Second)
	}()
	if captured == nil || !errors.Is(captured.Err(), context.Canceled) {
		t.Fatal("panicking timeout reporter leaked its timer context")
	}
}

func TestRunDeadlineAndAttemptLimit(t *testing.T) {
	for _, tc := range []struct {
		name         string
		run, attempt time.Duration
		want         string
	}{
		{"attempt first", time.Second, 20 * time.Millisecond, ExecutionTimeoutReason},
		{"run first", 20 * time.Millisecond, time.Second, RunTimeoutReason},
		{"no attempt limit", 20 * time.Millisecond, 0, RunTimeoutReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := WithRunTimeout(t.Context(), tc.run)
			defer cancel()
			lease := newTestLease()
			lease.Contract.ExecutionTimeout = tc.attempt
			source := &stubTaskSource{}
			runner := NewRunnerRuntime(lease, &stubProvisioner{}, &blockingEngine{}, &stubGateRunner{}, source)
			err := runner.Run(ctx)
			if source.failReason != tc.want || source.completed || source.escalated {
				t.Fatalf("terminal %+v, err=%v", source, err)
			}
			if tc.want == ExecutionTimeoutReason {
				if !errors.Is(err, ErrExecutionTimeout) {
					t.Fatalf("attempt error %v", err)
				}
			} else {
				var handled *HandledRunError
				if !errors.As(err, &handled) || handled.Reason != tc.want || errors.Is(err, ErrExecutionTimeout) {
					t.Fatalf("run error %v", err)
				}
			}
		})
	}
}

func TestRunDeadlineRefusedReport(t *testing.T) {
	ctx, cancel := WithRunTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	source := &stubTaskSource{failErr: errors.New("refused")}
	runner := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, &blockingEngine{}, &stubGateRunner{}, source)
	var report *TerminalReportError
	if err := runner.Run(ctx); !errors.As(err, &report) || report.Report != TerminalReportFail || source.completed || source.escalated {
		t.Fatalf("terminal %+v err=%v", source, err)
	}
}

func TestRunDeadlineDuringAttemptDrain(t *testing.T) {
	ctx, cancel := WithRunTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	lease := newTestLease()
	lease.Contract.ExecutionTimeout = 20 * time.Millisecond
	source := &stubTaskSource{}
	engine := attemptEffectEngine(func(attempt context.Context, _ *Workspace) (gate.StageOutput, error) {
		<-attempt.Done()
		if ctx.Err() != nil {
			t.Fatal("attempt cap did not fire first")
		}
		<-ctx.Done() // Simulate teardown crossing the run deadline.
		return gate.StageOutput{}, attempt.Err()
	})
	runner := NewRunnerRuntime(lease, &stubProvisioner{}, engine, &stubGateRunner{}, source)
	err := runner.Run(ctx)
	if !errors.Is(err, ErrExecutionTimeout) || source.failReason != ExecutionTimeoutReason {
		t.Fatalf("terminal %+v, err=%v", source, err)
	}
}

func TestRunDeadlineTerminalSelection(t *testing.T) {
	for _, early := range []bool{true, false} {
		t.Run(fmt.Sprintf("prepared_in_time=%t", early), func(t *testing.T) {
			source := &stubTaskSource{}
			f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: newTestLease(), Source: source, Provisioner: &stubProvisioner{}})
			ctx, cancel := WithRunTimeout(f.Context(t.Context()), 100*time.Millisecond)
			defer cancel()
			request := Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}}
			if !early {
				<-ctx.Done()
			}
			report, err := f.Prepare(ctx, request)
			if early {
				if err != nil {
					t.Fatal(err)
				}
				<-ctx.Done()
				if err := f.Finalize(report, request); err != nil || !source.completed || source.failReason != "" {
					t.Fatalf("prepared completion lost: %+v err=%v", source, err)
				}
				return
			}
			if !errors.Is(err, errRunDeadline) || report != nil {
				t.Fatalf("late notification admitted: %v %v", report, err)
			}
			err = f.FinishRun(ctx, err)
			if source.completed || source.failReason != RunTimeoutReason {
				t.Fatalf("late selection: %+v err=%v", source, err)
			}
		})
	}
}
