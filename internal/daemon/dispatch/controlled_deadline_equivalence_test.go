package dispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestIntersectContextsControlledMatchesRealExpiry(t *testing.T) {
	for _, scenario := range []string{"primary-expiry", "secondary-expiry", "expired", "primary-cancel", "secondary-cancel", "explicit-release"} {
		t.Run(scenario, func(t *testing.T) {
			type marker struct{}
			start := time.Now()
			primary, cancelPrimary := context.WithCancelCause(context.WithValue(t.Context(), marker{}, "primary"))
			t.Cleanup(func() { cancelPrimary(nil) })
			secondary, cancelSecondary := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancelSecondary(nil) })
			a, b := primary, secondary
			cause := errors.New("input cause")
			var cancelDeadline context.CancelFunc = func() {}
			var later context.Context
			var cancelLater context.CancelFunc = func() {}
			switch scenario {
			case "primary-expiry":
				a, cancelDeadline = context.WithDeadlineCause(primary, start.Add(100*time.Millisecond), cause)
				b, cancelLater = context.WithDeadlineCause(secondary, start.Add(250*time.Millisecond), errors.New("later secondary expiry"))
				later = b
			case "secondary-expiry":
				b, cancelDeadline = context.WithDeadlineCause(secondary, start.Add(100*time.Millisecond), cause)
				a, cancelLater = context.WithDeadlineCause(primary, start.Add(250*time.Millisecond), errors.New("later primary expiry"))
				later = a
			case "expired":
				b, cancelDeadline = context.WithDeadlineCause(secondary, start.Add(-time.Second), cause)
			}
			t.Cleanup(cancelDeadline)
			t.Cleanup(cancelLater)
			real, releaseReal := intersectContexts(a, b)
			t.Cleanup(releaseReal)
			controlled, releaseControlled := intersectControlledContexts(a, b)
			t.Cleanup(releaseControlled)
			observe := func(phase string) {
				t.Helper()
				rd, rok := real.Deadline()
				cd, cok := controlled.Deadline()
				t.Logf("%s elapsed=%s deadline=%s real=%v controlled=%v", phase, time.Since(start), rd, real.Err(), controlled.Err())
				if rok != cok || !rd.Equal(cd) || real.Err() != controlled.Err() || context.Cause(real) != context.Cause(controlled) ||
					real.Value(marker{}) != controlled.Value(marker{}) {
					t.Fatalf("%s: intersection mismatch: real=(%s,%v,%v,%v), controlled=(%s,%v,%v,%v)",
						phase, rd, rok, real.Err(), context.Cause(real), cd, cok, controlled.Err(), context.Cause(controlled))
				}
			}
			wait := func(ctx context.Context) {
				t.Helper()
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
					t.Fatal("intersection did not propagate")
				}
			}
			if scenario == "expired" {
				wait(real)
				wait(controlled)
			}
			observe("entry")
			switch scenario {
			case "primary-cancel":
				cancelPrimary(cause)
			case "secondary-cancel":
				cancelSecondary(cause)
			case "explicit-release":
				releaseReal()
				releaseControlled()
			}
			wait(real)
			wait(controlled)
			observe("winner")
			if later != nil {
				wait(later)
				observe("losing physical expiry")
			}
			cancelPrimary(errors.New("losing primary event"))
			cancelSecondary(errors.New("losing secondary event"))
			observe("losing events")
			releaseReal()
			releaseControlled()
			observe("release")
		})
	}
}

func TestIntersectContextsCallerRealExpiry(t *testing.T) {
	for _, callerIsSecondary := range []bool{false, true} {
		caller, stopCaller := context.WithTimeout(t.Context(), 20*time.Millisecond)
		preparation, stopPreparation := context.WithTimeout(t.Context(), time.Minute)
		a, b := caller, preparation
		if callerIsSecondary {
			a, b = b, a
		}
		ctx, release := intersectContexts(a, b)
		<-ctx.Done()
		got, _ := ctx.Deadline()
		want, _ := caller.Deadline()
		if !got.Equal(want) || ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != context.DeadlineExceeded || preparation.Err() != nil {
			t.Errorf("real caller expiry: secondary=%v deadline=%v want=%v err=%v cause=%v preparation=%v",
				callerIsSecondary, got, want, ctx.Err(), context.Cause(ctx), preparation.Err())
		}
		release()
		stopCaller()
		stopPreparation()
	}
}

func TestDetachedCleanupRealExpiry(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		type marker struct{}
		parent := context.WithValue(t.Context(), marker{}, "identity")
		if scoped {
			var scope *SchedulerCleanupScope
			parent, scope = NewSchedulerInvocationContext(parent)
			t.Cleanup(scope.Close)
		}
		caller, stopCaller := context.WithCancel(parent)
		stopCaller()
		cutoff := time.Now().Add(50 * time.Millisecond)
		ctx, release := DetachedCleanupContext(context.WithValue(caller, schedulerRecoveryDeadlineKey{}, cutoff))
		t.Cleanup(release)
		deadline, _ := ctx.Deadline()
		if !deadline.Equal(cutoff) || ctx.Err() != nil || ctx.Value(marker{}) != "identity" {
			t.Fatalf("detached entry: scoped=%v deadline=%v cutoff=%v err=%v value=%v", scoped, deadline, cutoff, ctx.Err(), ctx.Value(marker{}))
		}
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != context.DeadlineExceeded {
			t.Fatalf("detached real expiry: err=%v cause=%v", ctx.Err(), context.Cause(ctx))
		}
		release()
	}
}

type reconcileDeadlineEnqueuer struct{ TaskEnqueuer }

type reconcileDeadlineBackend struct {
	SchedulerBackend
	discover func(context.Context) error
}

func (b reconcileDeadlineBackend) ReconcileSchedulerDispatch(ctx context.Context, _ daemonproto.SchedulerDispatchReconcileParams) (daemonproto.SchedulerDispatchReconcileResult, error) {
	return daemonproto.SchedulerDispatchReconcileResult{}, b.discover(ctx)
}

func TestReconcileSchedulerRealCapExpiry(t *testing.T) {
	t.Cleanup(SetDispatchCleanupGraceForTest(time.Second))
	start := time.Now()
	service := NewService(Deps{ProjectRoot: t.TempDir(), Enqueuer: reconcileDeadlineEnqueuer{}})
	entered, joined := false, false
	backend := reconcileDeadlineBackend{discover: func(ctx context.Context) error {
		entered = true
		defer func() { joined = true }()
		cutoff, ok := ctx.Value(schedulerRecoveryDeadlineKey{}).(time.Time)
		d, bounded := ctx.Deadline()
		if !ok || !bounded || !cutoff.Equal(d) || cutoff.Before(start.Add(dispatchCleanupGrace)) {
			t.Errorf("real reconciliation lost its 5s recovery cutoff: cutoff=%s deadline=%s", cutoff, d)
		}
		<-ctx.Done()
		t.Logf("real reconciliation expired at %s elapsed=%s", cutoff, time.Since(start))
		return ctx.Err()
	}}
	next, err := service.ReconcileScheduler(t.Context(), backend, daemonproto.SchedulerDispatchContractResult{ProviderNamespace: "test"})
	if next != nil || !entered || !joined || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrSchedulerRecoveryPending) {
		t.Fatalf("actual discovery did not expire and join under the real cap: next=%v entered=%v joined=%v err=%v", next, entered, joined, err)
	}
}

func TestManualCallerExpiryKeepsAbsoluteRecoveryCap(t *testing.T) {
	type marker struct{}
	start := time.Now()
	original := start.Add(3 * time.Second)
	callerEvent, cleanupEvent := make(chan struct{}), make(chan struct{})
	parent, stop := controlledDeadline(context.WithValue(t.Context(), marker{}, "captured"), original, func(time.Duration) <-chan struct{} { return callerEvent })
	defer stop()
	arms := 0
	ctx := execproc.WithTimeoutSource(parent, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		if arm.Owner != "dispatch-detached-cleanup" || arm.Duration <= 0 || arm.Duration > 3*time.Second {
			t.Errorf("unexpected manual reconciliation arm: %+v", arm)
			return nil
		}
		arms++
		t.Logf("detached owner armed elapsed=%s remaining=%s", time.Since(start), arm.Duration)
		return cleanupEvent
	})
	service := NewService(Deps{ProjectRoot: t.TempDir(), Enqueuer: reconcileDeadlineEnqueuer{}})
	backend := reconcileDeadlineBackend{discover: func(ctx context.Context) error {
		cap, ok := ctx.Value(schedulerRecoveryDeadlineKey{}).(time.Time)
		if !ok || !cap.Equal(original) {
			t.Fatalf("stored recovery cutoff=%s, original=%s", cap, original)
		}
		close(callerEvent)
		awaitSchedulerExpiry(t, ctx)
		detached, join := DetachedCleanupContext(ctx)
		defer join()
		cutoff, _ := detached.Deadline()
		if !cutoff.Equal(original) || detached.Err() != nil || detached.Value(marker{}) != "captured" {
			t.Fatalf("unexpected detached entry: cutoff=%s err=%v value=%v", cutoff, detached.Err(), detached.Value(marker{}))
		}
		close(cleanupEvent)
		awaitSchedulerExpiry(t, detached)
		t.Logf("original recovery cutoff unchanged=%s join elapsed=%s", cutoff, time.Since(start))
		past := time.Now().Add(-time.Minute)
		expired, release := DetachedCleanupContext(context.WithValue(ctx, schedulerRecoveryDeadlineKey{}, past))
		defer release()
		d, _ := expired.Deadline()
		if !d.Equal(past) || expired.Err() != context.DeadlineExceeded {
			t.Fatalf("past recovery cutoff was restarted: %s %v", d, expired.Err())
		}
		return ctx.Err()
	}}
	_, err := service.ReconcileScheduler(ctx, backend, daemonproto.SchedulerDispatchContractResult{ProviderNamespace: "test"})
	if !errors.Is(err, ErrSchedulerRecoveryPending) || arms != 1 {
		t.Fatalf("manual recovery returned %v, detached arms=%d", err, arms)
	}
}

func awaitSchedulerExpiry(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("manual timer did not propagate")
	}
	if ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != context.DeadlineExceeded {
		t.Fatalf("manual timer propagated err=%v cause=%v", ctx.Err(), context.Cause(ctx))
	}
}
