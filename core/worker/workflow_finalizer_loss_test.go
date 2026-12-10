package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

var workflowFinalizerLossSources = []string{"parent_cancel", "provider_cancel", "heartbeat_refusal", "heartbeat_snapshot", "expired", "not_found", "owner_mismatch", "renewal_refusal", "renewal_unavailable", "checkpoint_cleanup"}

type finalizerLossCheckpointStore struct {
	executor.CheckpointStore
	beforeDelete func()
}

func (s finalizerLossCheckpointStore) DeleteCheckpoint(ctx context.Context, id string) error {
	s.beforeDelete()
	return s.CheckpointStore.DeleteCheckpoint(ctx, id)
}

func TestWorkflowRunnerConfirmedOutcomeLossSources(t *testing.T) {
	for _, path := range []string{"complete", "declared", "timeout", "progress", "partial", "human", "mixed", "budget", "unavailable", "handler"} {
		for _, source := range workflowFinalizerLossSources {
			for _, before := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/before_confirmation=%v", path, source, before), func(t *testing.T) {
					f, kind := workflowFinalizerCase(t, path)
					runFinalizerLossRow(t, f, kind, source, before, false)
				})
			}
		}
	}
}

func TestWorkerFallbackConfirmedOutcomeLossSources(t *testing.T) {
	for _, path := range []string{"workflow", "factory"} {
		for _, source := range workflowFinalizerLossSources {
			for _, before := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/before_confirmation=%v", path, source, before), func(t *testing.T) {
					f := newWorkflowContractFixture(t)
					cause := errors.New("fallback execution failed")
					if path == "factory" {
						f.lease.Workflow = nil
						f.factoryErr = cause
					} else {
						f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) { return gate.StageOutput{}, cause }
					}
					runFinalizerLossRow(t, f, "fail", source, before, path == "factory")
				})
			}
		}
	}
}

func TestWorkerFinalizerScheduledExpiry(t *testing.T) {
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprintf("before_confirmation=%v", before), func(t *testing.T) {
			f, kind := workflowFinalizerCase(t, "complete")
			runFinalizerLossRow(t, f, kind, "scheduled_expiry", before, false)
		})
	}
}

func admitFinalizerLossRenewal(t *testing.T, loop *WorkerLoop, handle *LeaseHandle, ttl time.Duration) func() {
	t.Helper()
	controller := newRenewalController(handle, loop.leaser.(LeaseRenewer), time.Second)
	clock := &initialRenewalClock{}
	installRenewalDeadlineClock(controller, clock)
	controller.now = clock.now
	var expire func()
	controller.schedule = func(_ time.Duration, callback func()) renewalTimer {
		expire = callback
		return renewalManualTimer{}
	}
	controller.observer = newLeaseRenewalObserver()
	if err := controller.admit(ttl, false); err != nil {
		t.Fatal(err)
	}
	if expire == nil {
		t.Fatal("renewal did not schedule expiry")
	}
	handle.mu.Lock()
	handle.renewal = controller
	handle.mu.Unlock()
	t.Cleanup(controller.stop)
	deadline := controller.deadline
	return func() {
		clock.advance(deadline.Sub(clock.now()))
		expire()
	}
}

func runFinalizerLossRow(t *testing.T, f *workflowContractFixture, kind, source string, before, factory bool) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	loop := f.loop(true, nil)
	var published, released atomic.Int32
	loop.SetLeaseLossObserver(func(executor.LeaseLoss, string) { published.Add(1) })
	lease, handle, captureErr := loop.captureExecution(ctx, f.lease, func() { released.Add(1) })
	if captureErr != nil {
		t.Fatal(captureErr)
	}
	defer loop.retireExecution(handle)
	// Freeze lease time so only the selected loss can cross confirmation.
	expire := admitFinalizerLossRenewal(t, loop, handle, lease.LeaseTimeout)
	stale := loop.snapshotHandles()
	cause := errors.New("loss injection cause")
	reached := false
	inject := func() {
		if reached {
			return
		}
		if !before {
			snapshot := handle.outcome.Snapshot()
			if !snapshot.Confirmed || snapshot.ConfirmationTransitions != 1 || snapshot.Loss != nil {
				t.Fatalf("late-loss precondition failed: snapshot=%+v reports=%v", snapshot, f.trace.reports())
			}
		}
		reached = true
		switch source {
		case "parent_cancel":
			cancel(context.Canceled)
			_ = handle.LossError()
		case "provider_cancel":
			handle.Lose(executor.LeaseLossCancelled, cause)
		case "heartbeat_refusal":
			loop.refuseHeartbeat(cause)
		case "heartbeat_snapshot":
			stale[0].Lose(executor.LeaseLossHeartbeatRefused, cause)
		case "expired", "checkpoint_cleanup":
			handle.Lose(executor.LeaseLossExpired, cause)
		case "scheduled_expiry":
			expire()
		case "not_found":
			handle.Lose(executor.LeaseLossNotFound, cause)
		case "owner_mismatch":
			handle.Lose(executor.LeaseLossOwnerMismatch, cause)
		case "renewal_refusal":
			handle.loseRenewal(executor.LeaseLossRenewalRefused, cause)
		case "renewal_unavailable":
			handle.loseRenewal(executor.LeaseLossRenewalUnavailable, cause)
		default:
			t.Fatalf("unknown loss source %s", source)
		}
	}
	if before {
		inject()
	}
	if source == "checkpoint_cleanup" && !before {
		loop.SetCheckpointStore(finalizerLossCheckpointStore{CheckpointStore: f.store, beforeDelete: inject})
	}
	accepted := loop.executionLoop(handle).runTaskBody(handle.Context(), lease)
	if !before {
		inject()
	}
	resolved := executor.ResolveRunOutcome(handle.Context(), accepted)
	timeoutUnknown := errors.Is(accepted, executor.ErrExecutionTimeout)
	if timeoutUnknown {
		drain := executor.ProcessDrainEvidenceFromContext(handle.Context())
		t.Logf("timeout drain trace: state=%s evidence=%d unresolved=%v confirmed=%v trace=%v", drain.State, len(drain.Evidence), executor.AttemptDrainFromContext(handle.Context()).Unknown(), handle.outcome.Confirmed(), f.trace.snapshot())
		if drain.State != "unknown" || len(drain.Evidence) != 0 {
			t.Fatalf("timeout fixture drain setup changed: %+v", drain)
		}
	}
	if !reached {
		t.Fatal("loss injection was not reached")
	}
	if before {
		if !errors.Is(resolved, executor.ErrLeaseLost) || handle.outcome.Confirmed() || handle.outcome.Snapshot().ConfirmationTransitions != 0 || handle.CanCleanup() {
			t.Fatalf("preconfirmation loss lost authority: %v", resolved)
		}
		if source == "scheduled_expiry" {
			var loss *executor.LeaseLostError
			if !errors.As(resolved, &loss) || loss.Loss.Reason != executor.LeaseLossExpired {
				t.Fatalf("scheduled expiry returned another loss: %v", resolved)
			}
		}
		f.trace.wantReports(t)
		f.evidence(t, false, true)
		// The latch is visible before the winning callback finishes. Join the
		// existing observation boundary before inspecting callback counters.
		select {
		case <-handle.observed:
		case <-time.After(time.Second):
			t.Fatal("winning loss publication did not finish")
		}
		if published.Load() == 0 || released.Load() != 1 {
			t.Fatal("winning loss did not publish and release")
		}
		return
	}
	if errors.Is(resolved, executor.ErrLeaseLost) || !handle.outcome.Confirmed() || handle.LossError() != nil || kind == "complete" && resolved != nil {
		t.Fatalf("confirmed outcome overwritten by late loss: accepted=%v resolved=%v snapshot=%+v", accepted, resolved, handle.outcome.Snapshot())
	}
	if kind != "complete" && !errors.Is(resolved, executor.ErrExecutionTimeout) {
		assertHandled(t, resolved)
	}
	if handle.outcome.Snapshot().ConfirmationTransitions != 1 || published.Load() != 0 || released.Load() != 0 || context.Cause(handle.Context()) != nil {
		t.Fatal("confirmed terminal accepted late ownership loss or confirmed more than once")
	}
	f.trace.wantReports(t, kind)
	// AC 9 retains the workspace on unknown drain. This timeout mock has
	// no observed process scopes (pinned above), never positive census proof.
	// Keep the fixture's existing checkpoint contract and all latch assertions.
	f.evidence(t, kind == "escalate" && !factory || timeoutUnknown, false)
}

type shutdownFallbackSource struct {
	*workflowContractBackend
	cancel context.CancelFunc
	t      *testing.T
}

func (s shutdownFallbackSource) Fail(ctx context.Context, token, reason string) error {
	s.cancel()
	if ctx.Err() != nil {
		s.t.Fatalf("determined fallback inherited shutdown cancellation: %v", ctx.Err())
	}
	if _, ok := ctx.Deadline(); !ok {
		s.t.Fatal("fallback report has no deadline")
	}
	return s.workflowContractBackend.Fail(ctx, token, reason)
}

func TestWorkerFallbackDeterminedOutcomeSurvivesShutdown(t *testing.T) {
	for _, path := range []string{"workflow", "factory"} {
		t.Run(path, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			cause := errors.New("determined execution failure")
			if path == "factory" {
				f.lease.Workflow = nil
				f.factoryErr = cause
			} else {
				f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) { return gate.StageOutput{}, cause }
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			assertHandled(t, f.loop(true, shutdownFallbackSource{f.backend, cancel, t}).runTask(ctx, f.lease))
			if ctx.Err() == nil {
				t.Fatal("shutdown injection was not reached")
			}
			f.trace.wantReports(t, "fail")
			if !slices.Equal(f.backend.committed, []string{"fail"}) {
				t.Fatal("fallback was not delivered exactly once")
			}
			f.evidence(t, false, false)
		})
	}
}

func TestWorkerFallbackFinalizerOutcomeMatrix(t *testing.T) {
	for _, path := range []string{"factory", "engine", "parse", "gate", "policy_fail"} {
		for _, arm := range []string{"accepted", "refused", "unknown"} {
			t.Run(path+"/"+arm, func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				cause := errors.New("ordinary infrastructure failure")
				switch path {
				case "factory":
					f.lease.Workflow = nil
					f.factoryErr = cause
				case "engine":
					f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) { return gate.StageOutput{}, cause }
				case "parse":
					f.lease.Workflow.ProcessYAML = "invalid: ["
				case "gate":
					f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) { return nil, cause }
				case "policy_fail":
					f.lease.Workflow.ProcessYAML += "   on_unavailable: fail\n"
					f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
						return nil, workflowContractUnavailable()
					}
				}
				if arm != "accepted" {
					f.backend.reportErr["fail"] = cause
					f.backend.commitBeforeError = arm == "unknown"
				}
				err := f.loop(true, nil).runTask(context.Background(), f.lease)
				f.trace.wantReports(t, "fail")
				if arm == "accepted" {
					assertHandled(t, err)
					f.evidence(t, false, false)
				} else {
					assertTerminalError(t, err, "fail", cause)
					f.evidence(t, path != "factory", true)
					if slices.Contains(f.trace.snapshot(), "cleanup") {
						t.Fatal("workspace removed before fallback acknowledgment")
					}
				}
			})
		}
	}
}
