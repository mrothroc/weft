package cliexec

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gitcompat"
)

type launchGitStep string

// Every named step is bounded by the verification ceiling (launchGitBudget),
// an earlier invocation timeout or the parent deadline, never by an allowance
// of its own. A separate 2s per-step cut-off refused a launch when one
// `git remote` exec stalled on a loaded shared host (load average 31), although
// the whole verification fits the ceiling by an order of magnitude: on that
// host under package-test load (vmq 20261206T043030-36844-t8656-measure-m4,
// 720 samples, load average 7.5-43) the per-step p99 was 88ms and max 182ms,
// and the total p99 432ms and max 534ms. A cut-off below the ceiling only
// refused transient stalls the ceiling would have absorbed; a hung step still
// refuses at the ceiling with a timeout naming that step.

const (
	launchGitWorkspace    launchGitStep = "workspace preparation"
	launchGitLookup       launchGitStep = "PATH lookup"
	launchGitVersion      launchGitStep = "version check"
	launchGitDiscovery    launchGitStep = "repository discovery"
	launchGitConfig       launchGitStep = "counted-config check"
	launchGitRemotes      launchGitStep = "remote listing"
	launchGitScopedConfig launchGitStep = "ad hoc push configuration"
	launchGitReset        launchGitStep = "reset push URL verification"
	launchGitFallback     launchGitStep = "fallback push URL verification"
	launchGitDiagnosis    launchGitStep = "compatibility diagnosis"
)

func (step launchGitStep) command() string {
	switch step {
	case launchGitVersion, launchGitDiagnosis:
		return "git --version"
	case launchGitDiscovery:
		return "git rev-parse --absolute-git-dir"
	case launchGitConfig:
		return "git config --get-all weft.launchProbe"
	case launchGitRemotes:
		return "git remote"
	case launchGitReset, launchGitFallback:
		return "git remote get-url --push --all <remote>"
	default:
		return "git"
	}
}

type launchGitLimit struct {
	kind                string
	budget              time.Duration
	durationUnavailable bool
}

// LaunchGitTimeoutError identifies an expired push-protection verification.
type LaunchGitTimeoutError struct {
	BudgetKind string
	Budget     time.Duration
	Step       string
	Command    string
	unknown    bool
}

func (e *LaunchGitTimeoutError) Error() string {
	budget := fmt.Sprintf("%s %s budget", e.Budget, e.BudgetKind)
	if e.unknown {
		budget = e.BudgetKind + " budget (duration unavailable)"
	}
	return fmt.Sprintf("engine launch refused: Git push-protection verification timed out during %s (%s), exceeding the %s. Push protection remains enabled.", e.Step, e.Command, budget)
}

func (*LaunchGitTimeoutError) Unwrap() []error {
	return []error{errLaunchGit, context.DeadlineExceeded}
}

func timedOutGit(step launchGitStep, limit launchGitLimit) error {
	return &LaunchGitTimeoutError{BudgetKind: limit.kind, Budget: limit.budget, Step: string(step), Command: step.command(), unknown: limit.durationUnavailable}
}

// Hooks are private and receive only fixed step labels, timing and outcome.
type launchGitHooks struct {
	timeoutSource execproc.TimeoutSource
	observe       func(step launchGitStep, started, finished time.Time, outcome string)
}

type launchGitVerification struct {
	ctx, parent       context.Context
	started, deadline time.Time
	limit             launchGitLimit
	step              launchGitStep
	stepCtx           context.Context
	hooks             launchGitHooks
	scratch           *launchGitScratch
}

func newLaunchGitVerification(parent context.Context, invoked time.Duration, started time.Time, hooks launchGitHooks) (*launchGitVerification, context.CancelFunc) {
	limit := launchGitLimit{kind: "verification", budget: launchGitBudget}
	if invoked > 0 && invoked < limit.budget {
		limit = launchGitLimit{kind: "invocation", budget: invoked}
	}
	deadline := started.Add(limit.budget)
	clean := execproc.WithoutValues(parent)
	var ctx context.Context
	var cancel context.CancelFunc
	if hooks.timeoutSource == nil || !time.Now().Before(deadline) || parent.Err() != nil {
		ctx, cancel = execproc.DeadlineContext(clean, deadline, nil)
	} else {
		ctx, cancel = execproc.TimeoutContext(clean, time.Until(deadline), hooks.timeoutSource)
	}
	return &launchGitVerification{ctx: ctx, parent: parent, started: started, deadline: deadline, limit: limit, hooks: hooks}, cancel
}

func (v *launchGitVerification) startStep(step launchGitStep, started time.Time) (context.CancelFunc, error) {
	v.step, v.stepCtx = step, nil
	if err := v.interruption(step, started); err != nil {
		return nil, err
	}
	var cancel context.CancelFunc
	v.stepCtx, cancel = execproc.DeadlineContext(v.ctx, v.deadline, nil)
	return cancel, nil
}

func (v *launchGitVerification) lookup(env []string) (string, error) {
	started := time.Now()
	cancel, err := v.startStep(launchGitLookup, started)
	if err != nil {
		v.observe(launchGitLookup, started, started, err)
		return "", err
	}
	defer cancel()
	// The resolver checks immediately after each lookup operation. Keep its
	// selected refusal if a deadline expires after that decision.
	git, err := resolveLaunchGit(env, func() error {
		return v.interruption(launchGitLookup, time.Now())
	})
	v.observe(launchGitLookup, started, time.Now(), err)
	return git, err
}

func (v *launchGitVerification) interruption(step launchGitStep, at time.Time) error {
	deadline, limit := v.deadline, v.limit
	parentDeadline, hasParentDeadline := v.parent.Deadline()
	parentErr := v.parent.Err()
	if parentErr == context.Canceled {
		return unavailableGit("interrupted", context.Canceled)
	}
	// Only the parent's own expiry is a parent-deadline timeout. Its advertised
	// deadline is not: a TimeoutSource-driven attempt timer may fire before or
	// after it. An own limit spent strictly earlier still reports first.
	ownSpentFirst := hasParentDeadline && deadline.Before(parentDeadline) && !at.Before(deadline)
	if parentErr == context.DeadlineExceeded && !ownSpentFirst {
		limit := launchGitLimit{kind: "parent deadline"}
		if hasParentDeadline {
			limit.budget = max(0, parentDeadline.Sub(v.started))
		} else if attempt, ok := executor.ExecutionAttemptTimeout(v.parent); ok && attempt > 0 {
			limit.budget = attempt
		} else {
			limit.durationUnavailable = true
		}
		return timedOutGit(step, limit)
	}
	if v.hooks.timeoutSource != nil && v.ctx.Err() == context.DeadlineExceeded && parentErr == nil {
		return timedOutGit(step, v.limit)
	}
	if !at.Before(deadline) {
		return timedOutGit(step, limit)
	}
	return nil
}

func (v *launchGitVerification) observe(step launchGitStep, started, finished time.Time, err error) {
	if v.hooks.observe == nil {
		return
	}
	outcome := "completed"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		outcome = "timeout"
	case errors.Is(err, context.Canceled):
		outcome = "canceled"
	case err != nil:
		outcome = "refused"
	}
	v.hooks.observe(step, started, finished, outcome)
}

func runLaunchGitStep[T any](v *launchGitVerification, step launchGitStep, operation func() (T, error), interpret func(T, error) error) (T, error) {
	started := time.Now()
	cancel, err := v.startStep(step, started)
	if err != nil {
		v.observe(step, started, started, err)
		var zero T
		return zero, err
	}
	defer cancel()
	value, err := operation()
	finished := time.Now()
	if stopped := v.interruption(step, finished); stopped != nil {
		err = stopped
	} else if interpret != nil {
		err = interpret(value, err)
	}
	v.observe(step, started, finished, err)
	return value, err
}

func (v *launchGitVerification) probe(step launchGitStep, spec execproc.Spec) (execproc.Result, error) {
	return runLaunchGitStep(v, step, func() (execproc.Result, error) {
		return execproc.Run(v.stepCtx, spec), nil
	}, func(result execproc.Result, _ error) error {
		if result.Class == execproc.Timeout || errors.Is(result.Err, context.DeadlineExceeded) {
			return timedOutGit(step, v.limit)
		}
		if result.StdoutTruncated || result.StderrTruncated {
			return unavailableGit("truncated_output", nil)
		}
		return nil
	})
}

func (v *launchGitVerification) checkVersion(git, root string, env []string, checker func(context.Context, string, string, []string, time.Duration) error) error {
	_, err := runLaunchGitStep(v, launchGitVersion, func() (struct{}, error) {
		// The step context enforces remaining time. A fixed subprocess bound (the
		// ceiling) lets overlapping launches share a probe after differing setup.
		return struct{}{}, checker(v.stepCtx, git, root, env, launchGitBudget)
	}, func(_ struct{}, err error) error {
		var facts *gitcompat.DiagnosticError
		switch {
		case errors.As(err, &facts) && facts.Status == "deadline":
			err = timedOutGit(launchGitVersion, launchGitLimit{kind: "version subprocess", budget: launchGitBudget})
		case errors.Is(err, context.DeadlineExceeded):
			err = timedOutGit(launchGitVersion, v.limit)
		case errors.Is(err, context.Canceled):
			err = unavailableGit("interrupted", context.Canceled)
		}
		return err
	})
	return err
}
