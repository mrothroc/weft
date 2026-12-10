package dispatch

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// These tests pin what a dispatch budget looks like to its callee when a test
// timer source stands in for the wall clock: the advertised deadline, which
// owner is armed, and the error and cause each way the budget can end.

type deadlineProbe struct{ budget *preparationBudget }

func (p *deadlineProbe) setPreparation(b *preparationBudget) { p.budget = b }
func (p *deadlineProbe) FinalizeSession(context.Context)     {}

type injectedTimer struct {
	arms  []execproc.TimeoutArm
	fired chan struct{}
}

func (i *injectedTimer) fire() { close(i.fired) }

// injectTimer installs an owned source that records every arm and fires only
// when the test says so. Any other owner is a wiring error.
func injectTimer(t *testing.T, ctx context.Context, owner string) (context.Context, *injectedTimer) {
	t.Helper()
	timer := &injectedTimer{fired: make(chan struct{})}
	return execproc.WithTimeoutSource(ctx, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		if arm.Owner != owner {
			t.Errorf("armed owner %q, want %q", arm.Owner, owner)
			return nil
		}
		timer.arms = append(timer.arms, arm)
		return timer.fired
	}), timer
}

// advertisedTestDeadline gives an event-driven parent the wall-clock deadline
// its event stands for, the way a controlled caller budget presents itself.
type advertisedTestDeadline struct {
	context.Context
	deadline time.Time
}

func (c advertisedTestDeadline) Deadline() (time.Time, bool) { return c.deadline, true }

func awaitInjectedDone(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("budget context did not end")
	}
}

func requireEnded(t *testing.T, ctx context.Context, wantErr, wantCause error) {
	t.Helper()
	awaitInjectedDone(t, ctx)
	if ctx.Err() != wantErr || context.Cause(ctx) != wantCause {
		t.Fatalf("budget ended err=%v cause=%v, want err=%v cause=%v", ctx.Err(), context.Cause(ctx), wantErr, wantCause)
	}
}

type injectedDeadlineSite struct {
	name   string
	owner  string
	budget time.Duration
	run    func(t *testing.T, parent context.Context, observe func(context.Context)) error
}

func injectedDeadlineSites() []injectedDeadlineSite {
	return []injectedDeadlineSite{
		{name: "preparation", owner: "dispatch-preparation", budget: time.Minute,
			run: func(t *testing.T, parent context.Context, observe func(context.Context)) error {
				service := NewService(Deps{ProjectRoot: t.TempDir(), PreparationTimeout: time.Minute})
				_, err := prepareAttempt(service, parent, func(ctx context.Context) (*deadlineProbe, error) {
					observe(ctx)
					return &deadlineProbe{}, ctx.Err()
				})
				return err
			}},
		{name: "reconcile", owner: "dispatch-reconcile", budget: dispatchCleanupGrace,
			run: func(t *testing.T, parent context.Context, observe func(context.Context)) error {
				service := NewService(Deps{ProjectRoot: t.TempDir(), Enqueuer: reconcileDeadlineEnqueuer{}})
				entered := false
				backend := reconcileDeadlineBackend{discover: func(ctx context.Context) error {
					entered = true
					cutoff, ok := ctx.Value(schedulerRecoveryDeadlineKey{}).(time.Time)
					deadline, bounded := ctx.Deadline()
					if !ok || !bounded || !cutoff.Equal(deadline) {
						t.Errorf("recovery cutoff=%s (present=%v) differs from the pass deadline=%s (bounded=%v)", cutoff, ok, deadline, bounded)
					}
					observe(ctx)
					return ctx.Err()
				}}
				_, err := service.ReconcileScheduler(parent, backend, daemonproto.SchedulerDispatchContractResult{ProviderNamespace: "test"})
				if !entered {
					t.Fatal("reconciliation never reached discovery")
				}
				return err
			}},
	}
}

func TestInjectedDeadlineFires(t *testing.T) {
	for _, site := range injectedDeadlineSites() {
		t.Run(site.name, func(t *testing.T) {
			parent, timer := injectTimer(t, t.Context(), site.owner)
			start := time.Now()
			err := site.run(t, parent, func(ctx context.Context) {
				deadline, bounded := ctx.Deadline()
				if !bounded || deadline.Before(start.Add(site.budget)) || deadline.After(time.Now().Add(site.budget)) {
					t.Fatalf("advertised deadline=%s bounded=%v, want %s after entry", deadline, bounded, site.budget)
				}
				if len(timer.arms) != 1 || timer.arms[0].Duration != site.budget {
					t.Fatalf("arms=%+v, want one for %s", timer.arms, site.budget)
				}
				if ctx.Err() != nil {
					t.Fatalf("budget ended before its timer fired: %v", ctx.Err())
				}
				timer.fire()
				requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
			})
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				t.Fatalf("site returned %v, want only deadline exceeded", err)
			}
		})
	}
}

func TestInjectedDeadlineParentCancelledFirst(t *testing.T) {
	for _, site := range injectedDeadlineSites() {
		t.Run(site.name, func(t *testing.T) {
			base, timer := injectTimer(t, t.Context(), site.owner)
			parent, cancel := context.WithCancelCause(base)
			defer cancel(nil)
			cause := errors.New("caller went away")
			err := site.run(t, parent, func(ctx context.Context) {
				cancel(cause)
				requireEnded(t, ctx, context.Canceled, cause)
				timer.fire()
				requireEnded(t, ctx, context.Canceled, cause)
			})
			if !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("site returned %v, want only cancellation", err)
			}
		})
	}
}

// The parent here is an ordinary context deadline, enforced by a timer and not
// by an injected event. It runs on the synctest clock, which advances only once
// every goroutine in the bubble is blocked, so no amount of setup or scheduling
// delay can spend the parent's deadline before the site reaches its callee.
func TestInjectedDeadlineParentRealDeadlineEarlier(t *testing.T) {
	for _, site := range injectedDeadlineSites() {
		t.Run(site.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base, timer := injectTimer(t, t.Context(), site.owner)
				parent, cancel := context.WithTimeout(base, 50*time.Millisecond)
				defer cancel()
				earlier, _ := parent.Deadline()
				err := site.run(t, parent, func(ctx context.Context) {
					deadline, bounded := ctx.Deadline()
					if !bounded || !deadline.Equal(earlier) {
						t.Fatalf("advertised deadline=%s bounded=%v, want the parent's %s", deadline, bounded, earlier)
					}
					if len(timer.arms) != 0 {
						t.Fatalf("a losing budget armed its timer: %+v", timer.arms)
					}
					if ctx.Err() != nil {
						t.Fatalf("the parent's deadline passed before the site reached its callee: %v", ctx.Err())
					}
					requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
				})
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("site returned %v, want deadline exceeded", err)
				}
			})
		})
	}
}

func TestInjectedDeadlineParentInjectedDeadlineEarlier(t *testing.T) {
	for _, site := range injectedDeadlineSites() {
		t.Run(site.name, func(t *testing.T) {
			base, timer := injectTimer(t, t.Context(), site.owner)
			parentFired := make(chan struct{})
			timed, cancel := execproc.TimeoutContext(base, time.Second, func(time.Duration) <-chan struct{} { return parentFired })
			defer cancel()
			earlier := time.Now().Add(time.Second)
			parent := advertisedTestDeadline{Context: timed, deadline: earlier}
			err := site.run(t, parent, func(ctx context.Context) {
				deadline, bounded := ctx.Deadline()
				if !bounded || !deadline.Equal(earlier) || len(timer.arms) != 0 || ctx.Err() != nil {
					t.Fatalf("entry deadline=%s bounded=%v arms=%+v err=%v, want the parent's %s unarmed", deadline, bounded, timer.arms, ctx.Err(), earlier)
				}
				close(parentFired)
				requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
			})
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				t.Fatalf("site returned %v, want only deadline exceeded", err)
			}
		})
	}
}

// Submission runs under the caller and the preparation budget together. With an
// injected preparation timer the earlier of the two still decides the deadline,
// the error and the cause. The caller's own deadline is an ordinary timer, so
// the scenarios run on the synctest clock, where it cannot pass during setup.
func TestInjectedPreparationDeadlineBoundsSubmission(t *testing.T) {
	for _, scenario := range []string{"preparation-fires", "preparation-already-fired", "caller-cancelled", "caller-deadline-earlier", "released"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				type marker struct{}
				base, timer := injectTimer(t, context.WithValue(t.Context(), marker{}, "caller"), "dispatch-preparation")
				caller, cancelCaller := context.WithCancelCause(base)
				defer cancelCaller(nil)
				service := NewService(Deps{ProjectRoot: t.TempDir(), PreparationTimeout: time.Minute})
				start := time.Now()
				probe, err := prepareAttempt(service, caller, func(context.Context) (*deadlineProbe, error) { return &deadlineProbe{}, nil })
				if err != nil {
					t.Fatal(err)
				}
				defer probe.budget.release()
				submitter := context.Context(caller)
				var callerDeadline time.Time
				if scenario == "caller-deadline-earlier" {
					var stop context.CancelFunc
					submitter, stop = context.WithTimeout(caller, 50*time.Millisecond)
					defer stop()
					callerDeadline, _ = submitter.Deadline()
				}
				if scenario == "preparation-already-fired" {
					timer.fire()
					awaitInjectedDone(t, probe.budget.ctx)
				}
				ctx, release := probe.budget.submissionContext(submitter)
				defer release()
				if scenario == "preparation-already-fired" {
					// No wait: a spent budget must refuse on return, before any effect.
					if ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != context.DeadlineExceeded {
						t.Fatalf("spent preparation budget returned a live submission context: err=%v cause=%v", ctx.Err(), context.Cause(ctx))
					}
					return
				}
				deadline, bounded := ctx.Deadline()
				if ctx.Err() != nil || !bounded || ctx.Value(marker{}) != "caller" || len(timer.arms) != 1 {
					t.Fatalf("entry err=%v bounded=%v value=%v arms=%+v", ctx.Err(), bounded, ctx.Value(marker{}), timer.arms)
				}
				switch scenario {
				case "preparation-fires":
					if deadline.Before(start.Add(time.Minute)) || deadline.After(time.Now().Add(time.Minute)) {
						t.Fatalf("submission deadline=%s, want the preparation budget's", deadline)
					}
					timer.fire()
					requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
				case "caller-cancelled":
					cause := errors.New("caller went away")
					cancelCaller(cause)
					requireEnded(t, ctx, context.Canceled, cause)
					timer.fire()
					requireEnded(t, ctx, context.Canceled, cause)
				case "caller-deadline-earlier":
					if !deadline.Equal(callerDeadline) {
						t.Fatalf("submission deadline=%s, want the caller's %s", deadline, callerDeadline)
					}
					requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
				case "released":
					probe.budget.release()
					requireEnded(t, ctx, context.Canceled, context.Canceled)
					release()
					release()
				}
			})
		})
	}
}

func TestInjectedDetachedCleanupDeadline(t *testing.T) {
	const owner = "dispatch-detached-cleanup"
	type marker struct{}
	enter := func(t *testing.T, scoped bool) (context.Context, context.CancelCauseFunc, *injectedTimer, *SchedulerCleanupScope) {
		base, timer := injectTimer(t, context.WithValue(t.Context(), marker{}, "identity"), owner)
		var scope *SchedulerCleanupScope
		if scoped {
			base, scope = NewSchedulerInvocationContext(base)
			t.Cleanup(scope.Close)
		}
		caller, cancel := context.WithCancelCause(base)
		t.Cleanup(func() { cancel(nil) })
		return caller, cancel, timer, scope
	}
	requireEntry := func(t *testing.T, ctx context.Context, timer *injectedTimer, earliest, latest time.Time, limit time.Duration) {
		t.Helper()
		deadline, bounded := ctx.Deadline()
		if !bounded || deadline.Before(earliest) || deadline.After(latest) || ctx.Err() != nil || ctx.Value(marker{}) != "identity" {
			t.Fatalf("entry deadline=%s bounded=%v err=%v value=%v, want within [%s, %s]", deadline, bounded, ctx.Err(), ctx.Value(marker{}), earliest, latest)
		}
		if len(timer.arms) != 1 || timer.arms[0].Duration <= 0 || timer.arms[0].Duration > limit {
			t.Fatalf("arms=%+v, want one within %s", timer.arms, limit)
		}
	}
	for _, scoped := range []bool{false, true} {
		scope := "unscoped "
		if scoped {
			scope = "scoped "
		}
		t.Run(scope+"fires", func(t *testing.T) {
			caller, _, timer, _ := enter(t, scoped)
			start := time.Now()
			ctx, release := DetachedCleanupContext(caller)
			defer release()
			requireEntry(t, ctx, timer, start.Add(dispatchCleanupGrace), time.Now().Add(dispatchCleanupGrace), dispatchCleanupGrace)
			timer.fire()
			requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
		})
		t.Run(scope+"survives a caller cancelled first", func(t *testing.T) {
			caller, cancel, timer, _ := enter(t, scoped)
			cancel(errors.New("caller went away"))
			start := time.Now()
			ctx, release := DetachedCleanupContext(caller)
			defer release()
			requireEntry(t, ctx, timer, start.Add(dispatchCleanupGrace), time.Now().Add(dispatchCleanupGrace), dispatchCleanupGrace)
			timer.fire()
			requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
		})
		t.Run(scope+"earlier recovery cutoff", func(t *testing.T) {
			caller, _, timer, _ := enter(t, scoped)
			cutoff := time.Now().Add(2 * time.Second)
			ctx, release := DetachedCleanupContext(context.WithValue(caller, schedulerRecoveryDeadlineKey{}, cutoff))
			defer release()
			requireEntry(t, ctx, timer, cutoff, cutoff, 2*time.Second)
			timer.fire()
			requireEnded(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded)
		})
		t.Run(scope+"released", func(t *testing.T) {
			caller, _, _, _ := enter(t, scoped)
			ctx, release := DetachedCleanupContext(caller)
			release()
			requireEnded(t, ctx, context.Canceled, context.Canceled)
			release()
		})
	}
	t.Run("scope closed first", func(t *testing.T) {
		caller, _, timer, scope := enter(t, true)
		ctx, release := DetachedCleanupContext(caller)
		defer release()
		scope.Close()
		requireEnded(t, ctx, context.Canceled, context.Canceled)
		timer.fire()
		requireEnded(t, ctx, context.Canceled, context.Canceled)
	})
}
