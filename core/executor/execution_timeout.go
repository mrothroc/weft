package executor

import (
	"context"
	"errors"
	"fmt"
	"time"
	"wefthq.dev/weft/core/execproc"
)

// ExecutionTimeoutReason is the single Fail reason for a handled contract
// execution timeout. Both runners (RunnerRuntime and the workflow runner)
// submit it, and callers classify the outcome with errors.Is(err,
// ErrExecutionTimeout).
const ExecutionTimeoutReason = "EXECUTION_TIMEOUT"

// ErrExecutionTimeout reports that a single engine execution exceeded the
// per-attempt cap carried in the lease contract (TaskContract.ExecutionTimeout).
// The task has already been reported failed through TaskSource.Fail with reason
// ExecutionTimeoutReason by the time Run returns this error, so callers can
// treat it as a handled failure that must still be distinguished from success.
//
// It deliberately does not wrap context.DeadlineExceeded: the contract cap is
// not the caller's context deadline, and the two must remain separable. A
// context that actually expired still surfaces as the raw context error.
var ErrExecutionTimeout = errors.New("execution timeout")

// ExecutionTimeoutError carries the contract cap that aborted the attempt.
// errors.Is(err, ErrExecutionTimeout) matches it directly.
type ExecutionTimeoutError struct {
	Timeout time.Duration
}

func (e *ExecutionTimeoutError) Error() string {
	return fmt.Sprintf("%s: attempt exceeded effective execution_timeout %s", ErrExecutionTimeout, e.Timeout)
}

func (e *ExecutionTimeoutError) Unwrap() error { return ErrExecutionTimeout }

func (e *ExecutionTimeoutError) Is(target error) bool { return target == ErrExecutionTimeout }

// TimeoutSource names the input that actually supplied an effective
// execution_timeout. A record must never name a source that did not win.
type TimeoutSource string

const (
	TimeoutSourcePerRunFlag    TimeoutSource = "per_run_flag"
	TimeoutSourceStage         TimeoutSource = "stage"
	TimeoutSourceExecutor      TimeoutSource = "executor"
	TimeoutSourceDaemonDefault TimeoutSource = "daemon_default"
)

// ResolveExecutionTimeoutSource is the sole timeout precedence rule. Authored
// overrides are validated by their config parsers; a legacy non-positive default
// is uncapped. It returns the winning duration and the tier that supplied it: a
// per-run override wins over the stage's and the executor's execution_timeout
// and over the daemon default. Pass nil where a tier does not apply.
func ResolveExecutionTimeoutSource(runOverride, stageOverride, executorOverride *time.Duration, daemonDefault time.Duration) (time.Duration, TimeoutSource) {
	if runOverride != nil {
		return *runOverride, TimeoutSourcePerRunFlag
	}
	if stageOverride != nil {
		return *stageOverride, TimeoutSourceStage
	}
	if executorOverride != nil {
		return *executorOverride, TimeoutSourceExecutor
	}
	return daemonDefault, TimeoutSourceDaemonDefault
}

// ResolveExecutionTimeout names the same single owner for the lease and config
// projections that must delegate to it. It returns the same pair as
// ResolveExecutionTimeoutSource, so the precedence order has one body.
func ResolveExecutionTimeout(runOverride, stageOverride, executorOverride *time.Duration, daemonDefault time.Duration) (time.Duration, TimeoutSource) {
	return ResolveExecutionTimeoutSource(runOverride, stageOverride, executorOverride, daemonDefault)
}

// EffectiveExecutionTimeout consumes an invocation-local result when present.
// Legacy leases carry either a frozen executor override or an effective scalar.
func EffectiveExecutionTimeout(lease TaskLease) time.Duration {
	if lease.StageExecution != nil {
		return lease.StageExecution.ExecutionTimeout
	}
	timeout, _ := ResolveExecutionTimeout(lease.Contract.RunExecutionTimeout, nil, lease.Contract.ExecutorDefaults[lease.RequiredEngine].ExecutionTimeout, lease.Contract.ExecutionTimeout)
	return timeout
}

type executionAttemptKey struct{}

// ExecutionAttemptTimeout identifies the runner-owned execution scope. Its actual
// deadline is ctx.Deadline(), including any earlier independent parent deadline.
// The metadata grants no lease authority and never restarts an execution timer.
func ExecutionAttemptTimeout(ctx context.Context) (time.Duration, bool) {
	timeout, ok := ctx.Value(executionAttemptKey{}).(time.Duration)
	return timeout, ok
}

// ExecutionAttemptContext bounds ONE engine execution by the contract's
// execution_timeout. A non-positive timeout means the cap is opt-in and the
// parent deadline is unchanged, so an uncapped run adds no deadline of its own.
//
// The returned release function lets the caller drop the per-attempt context the
// moment the engine returns, instead of holding the timer for the rest of the
// enclosing work. It is never nil, so callers may always defer or call it.
func ExecutionAttemptContext(parent context.Context, timeout time.Duration) (context.Context, func()) {
	parent = context.WithValue(parent, executionAttemptKey{}, timeout)
	if timeout <= 0 {
		return parent, func() {}
	}
	return execproc.TimeoutContext(parent, timeout, execproc.TimeoutSourceFromContext(parent, "launch-attempt"))
}

// IsExecutionTimeout reports whether a failed engine attempt was stopped by the
// contract's execution_timeout: attemptCtx (the context ExecutionAttemptContext
// returned for that attempt) hit its own deadline while parentCtx is still live.
// It is false for a nil error, false whenever parentCtx is already done (a
// parent cancellation or parent deadline is not a contract timeout), and false
// when only the ERROR says DeadlineExceeded: an engine's own internal deadline
// is an engine failure, not the contract cap, whether or not a cap is set.
//
// Reading attemptCtx.Err() after the attempt's release function ran is safe: a
// context keeps the first cause that ended it, so a fired deadline still reads
// as DeadlineExceeded. A retried attempt carries its own contract deadline and
// is classified against its own attempt context.
func IsExecutionTimeout(parentCtx, attemptCtx context.Context, err error) bool {
	if err == nil || attemptCtx == nil || parentCtx == nil {
		return false
	}
	if parentCtx.Err() != nil {
		return false
	}
	return errors.Is(attemptCtx.Err(), context.DeadlineExceeded)
}

// ExecutionTimeoutReporter is the one capability ReportExecutionTimeout needs:
// submitting the terminal Fail. TaskSource satisfies it, and so does any other
// lease-holding queue that can fail a lease without implementing the rest of
// TaskSource.
type ExecutionTimeoutReporter interface {
	Fail(ctx context.Context, leaseToken, reason string) error
}

// ReportExecutionTimeout submits the single terminal Fail for a timed-out engine
// attempt and returns the handled, non-success outcome. It is the one
// implementation shared by RunnerRuntime and the workflow runner.
//
// The report runs on a context detached from ctx's cancellation (its values are
// kept) and bounded on its own, so a cancelled or expired caller context cannot
// suppress the terminal report itself. A refused Fail
// returns a TerminalReportError wrapping the cause, and the caller must then
// preserve whatever recovery state it holds. An accepted Fail returns an
// ExecutionTimeoutError carrying the cap, which is never a success.
func ReportExecutionTimeout(ctx context.Context, source ExecutionTimeoutReporter, token string, timeout time.Duration) error {
	if loss := LeaseLossFromContext(ctx); loss != nil {
		return loss
	}
	failCtx, failCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer failCancel()
	failErr := source.Fail(failCtx, token, ExecutionTimeoutReason)
	if failErr != nil {
		return TerminalReportFailure(TerminalReportFail, failErr)
	}
	return &ExecutionTimeoutError{Timeout: timeout}
}
