//go:build unix

package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// A named placement run that loses its lease mid-execution is cancelled and
// RunOnce returns the typed loss; no ordinary terminal report or event is
// written after the loss, and the managed allocation is held rather than
// cleaned (disposition writes are suppressed under loss).
func TestRunOnceNamedPlacementLeaseLoss(t *testing.T) {
	f := newTrustWorkspace(t, false)
	f.lease.Run.Placement = "provider-v1"
	f.lease.Run.ProviderAdmissionKey = "accepted-key"
	f.lease.LeaseTimeout = 5 * time.Minute
	f.lease.Workflow = nil
	var lost atomic.Bool
	sink := &lossContractSink{afterLoss: &lost}
	calls, root := 0, ""
	engine := workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
		calls++
		if ws.ManagedIdentity == nil {
			t.Error("named run did not receive a managed allocation")
		}
		root = ws.RootDir
		ctx.Value(leaseHandleKey{}).(*LeaseHandle).Lose(executor.LeaseLossOwnerMismatch, errors.New("authority revoked"))
		lost.Store(true)
		if ctx.Err() == nil {
			t.Error("lease loss did not cancel named execution")
		}
		return gate.StageOutput{}, nil
	})
	backend := &poolEffectBackend{}
	runner := NewRunOnceExecutor(RunOnceConfig{
		PlacementExecutionProfile: providerCompletionProfile(f.lease.Run.Placement),
		ExecutionSettingsVersion:  executor.ExecutionSettingsVersion,
		Reporter:                  backend, Sink: sink, Provisioner: f.provider, Gates: approvingGates(),
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
	})
	_, err := runner.RunOnce(t.Context(), RunInput{
		Lease: *f.lease, Authority: backend, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational",
	})
	var loss *executor.LeaseLostError
	if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossOwnerMismatch || loss.Loss.TaskID != f.lease.TaskID || calls != 1 {
		t.Fatalf("want one typed owner-mismatch loss after one engine call, got calls=%d err=%v", calls, err)
	}
	if _, statErr := os.Stat(root); statErr != nil {
		t.Fatalf("managed allocation was not held after loss: %v", statErr)
	}
	trace := backend.trace.snapshot()
	for _, kind := range []string{"complete", "fail", "escalate"} {
		if n := countTrace(trace, kind); n != 0 {
			t.Fatalf("ordinary terminal %s written after loss (%d): %v", kind, n, trace)
		}
	}
	if len(backend.results) != 0 || sink.writes.Load() != 0 {
		t.Fatalf("effects after loss: results=%d sink_writes=%d", len(backend.results), sink.writes.Load())
	}
}

type runLossTestBackend struct {
	poolEffectBackend
	report   func(context.Context, executor.LeaseLoss) error
	complete func(context.Context) error
}

func (b *runLossTestBackend) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	return b.report(ctx, loss)
}

func (b *runLossTestBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	if b.complete != nil {
		if err := b.complete(ctx); err != nil {
			return err
		}
	}
	return b.poolEffectBackend.Complete(ctx, token, result)
}

func (*runLossTestBackend) ProcessDrainPolicy() executor.ProcessDrainPolicy {
	return executor.ProcessDrainPolicy{Provider: "fixture", HoldsUnknown: true}
}

func namedLossFixture(t *testing.T, backend *runLossTestBackend, execute workerRuntimeEngineFunc) (RunOnceConfig, RunInput) {
	t.Helper()
	f := newTrustWorkspace(t, false)
	f.lease.Run.Placement = "provider-v1"
	f.lease.Run.ProviderAdmissionKey = "accepted-key"
	f.lease.ExecutionID = "named-loss-execution"
	f.lease.LeaseTimeout = 5 * time.Minute
	f.lease.Workflow = nil
	return RunOnceConfig{
		PlacementExecutionProfile: providerCompletionProfile(f.lease.Run.Placement),
		ExecutionSettingsVersion:  executor.ExecutionSettingsVersion,
		Reporter:                  backend,
		Provisioner:               f.provider,
		Gates:                     approvingGates(),
		Workflow:                  NewWorkflowRunner(backend, nil, f.provider, nil),
		EngineFactory:             func(string) (executor.RuntimeEngine, error) { return execute, nil },
	}, RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: time.Second, NextSequence: 1}
}

func TestRunOnceNamedLossReportsAfterFinalizer(t *testing.T) {
	backend := &runLossTestBackend{}
	engineUnwound := false
	config, input := namedLossFixture(t, backend, func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		ctx.Value(leaseHandleKey{}).(*LeaseHandle).Lose(executor.LeaseLossExpired, nil)
		// Let a latch-time goroutine reach the reporter while the engine is
		// still on the stack and FinishRun cannot have started.
		synctest.Wait()
		engineUnwound = true
		return gate.StageOutput{}, nil
	})
	drain := executor.DrainEvidence{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "named-loss", NotStarted: true, DrainKnown: true}}}
	synctest.Test(t, func(t *testing.T) {
		var calls int
		var delivered executor.LeaseLoss
		backend.report = func(ctx context.Context, loss executor.LeaseLoss) error {
			calls++
			delivered = loss
			if !engineUnwound {
				t.Error("ReportLeaseLoss ran before the runner could finish finalizing")
			}
			binding, ok := executor.LeaseBindingFromContext(ctx)
			if !ok || !binding.Run.Equal(input.Lease.Run) || binding.TaskID != input.Lease.TaskID ||
				binding.ExecutionID != input.Lease.ExecutionID || binding.Lease != input.Lease.Run.Lease || ctx.Err() != nil {
				t.Error("report did not receive the live context for the exact grant")
			}
			gotDrain := executor.ProcessDrainEvidenceFromContext(ctx)
			if !executor.SameDrainEvidence(&gotDrain, &drain) {
				t.Error("report did not carry the original drain evidence")
			}
			return nil
		}
		var released atomic.Int32
		input.Release = func() { released.Add(1) }
		observation, err := NewRunOnceExecutor(config).RunOnce(executor.WithProcessDrainEvidence(t.Context(), drain), input)
		if !errors.Is(err, executor.ErrLeaseLost) || calls != 1 || released.Load() != 1 {
			t.Fatalf("want one loss acknowledgment before return and permit release, got calls=%d releases=%d err=%v", calls, released.Load(), err)
		}
		if delivered.ExecutionID != input.Lease.ExecutionID || delivered.TaskID != input.Lease.TaskID ||
			delivered.Lease != input.Lease.Run.Lease || delivered.Reason != executor.LeaseLossExpired {
			t.Fatal("report did not carry the latched loss identity")
		}
		disposition := requireNamedLossState(t, observation, "confirmed")
		var lost *executor.LeaseLostError
		if !errors.As(err, &lost) || !sameLeaseLoss(disposition.Identity, delivered) || !sameLeaseLoss(disposition.Identity, lost.Loss) || disposition.Err != nil {
			t.Fatal("confirmed disposition did not preserve the reported loss identity")
		}
	})
}

func TestRunOnceNamedLossUnconfirmed(t *testing.T) {
	for _, scenario := range []string{"refused", "deadline"} {
		t.Run(scenario, func(t *testing.T) {
			stalled := scenario == "deadline"
			backend := &runLossTestBackend{}
			var handle *LeaseHandle
			config, input := namedLossFixture(t, backend, func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
				handle = ctx.Value(leaseHandleKey{}).(*LeaseHandle)
				handle.Lose(executor.LeaseLossExpired, nil)
				return gate.StageOutput{}, nil
			})
			drain := executor.DrainEvidence{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "pending-loss", NotStarted: true, DrainKnown: true}}}
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				returned := make(chan struct{})
				reportErr := errors.New("report refused: " + input.Lease.LeaseToken)
				var firstReport time.Time
				backend.report = func(ctx context.Context, _ executor.LeaseLoss) error {
					calls++
					if firstReport.IsZero() {
						firstReport = time.Now()
					}
					if stalled {
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-returned:
							return errors.New("run returned while report was pending")
						}
					}
					return reportErr
				}
				var released atomic.Int32
				input.Release = func() { released.Add(1) }
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				observation, err := NewRunOnceExecutor(config).RunOnce(executor.WithProcessDrainEvidence(ctx, drain), input)
				returnedAt := time.Now()
				close(returned)
				cancel()
				synctest.Wait()
				if !errors.Is(err, executor.ErrLeaseLost) {
					t.Fatalf("run did not encounter lease loss: %v", err)
				}
				disposition := requireNamedLossState(t, observation, "unconfirmed")
				cause := reportErr
				if stalled {
					cause = context.DeadlineExceeded
				}
				var typed *RunLossReportError
				if disposition.Err == nil || !errors.As(disposition.Err, &typed) || !errors.Is(typed, cause) {
					t.Fatal("unconfirmed disposition did not preserve the typed report error and cause")
				}
				diagnostic := fmt.Sprintf("%v %+v %#v %v %+v %#v", disposition, disposition, disposition, typed, typed, typed)
				if strings.Contains(diagnostic, input.Lease.LeaseToken) {
					t.Error("loss disposition or delivery error printed the lease token")
				}
				if firstReport.IsZero() {
					t.Fatal("backend.report was never called; cannot measure loss delivery")
				}
				if elapsed := returnedAt.Sub(firstReport); elapsed > 5*time.Second {
					t.Errorf("loss delivery from first report to return exceeded 5s: %v", elapsed)
				}
				wantCalls := 3
				if stalled {
					wantCalls = 1
				}
				if calls != wantCalls || handle.lossProofConfirmed || released.Load() != 0 ||
					!executor.SameDrainEvidence(handle.outcome.LossProcessDrain(), &drain) {
					t.Errorf("unconfirmed delivery did not retain pending evidence: calls=%d want=%d confirmed=%t released=%d", calls, wantCalls, handle.lossProofConfirmed, released.Load())
				}
			})
		})
	}
}

func TestRunOnceNamedLossRacingTerminal(t *testing.T) {
	for _, timing := range []string{"in-flight-confirmed", "after-confirmed", "in-flight-unconfirmed"} {
		t.Run(timing, func(t *testing.T) {
			backend := &runLossTestBackend{}
			var handle *LeaseHandle
			config, input := namedLossFixture(t, backend, func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
				handle = ctx.Value(leaseHandleKey{}).(*LeaseHandle)
				synctest.Wait()
				return gate.StageOutput{}, nil
			})
			synctest.Test(t, func(t *testing.T) {
				late := timing == "after-confirmed"
				confirmed := timing != "in-flight-unconfirmed"
				injected := false
				inject := func() {
					injected = true
					if handle.outcome.Confirmed() != late {
						t.Error("loss injection reached the wrong side of terminal acknowledgment")
					}
					latched := handle.Lose(executor.LeaseLossOwnerMismatch, nil)
					if latched == late {
						t.Error("loss changed the arbitration of an already confirmed terminal")
					}
				}
				if late {
					config.renewalPump = func(_ *LeaseHandle, pump *renewalEventPump) {
						if pump == nil {
							inject()
						}
					}
				} else {
					backend.complete = func(context.Context) error {
						inject()
						if !confirmed {
							return errors.New("terminal acknowledgment unavailable")
						}
						return nil
					}
				}
				reportCalls := 0
				backend.report = func(context.Context, executor.LeaseLoss) error {
					reportCalls++
					return nil
				}
				observation, err := NewRunOnceExecutor(config).RunOnce(t.Context(), input)
				synctest.Wait()
				if !injected || !observation.Terminal.Attempted || observation.Terminal.Confirmed != confirmed ||
					observation.Terminal.Kind != executor.TerminalReportComplete || (!late && (err == nil) != confirmed) {
					t.Fatalf("terminal race not exercised as expected: injected=%t terminal=%+v err=%v", injected, observation.Terminal, err)
				}
				if confirmed {
					if reportCalls != 0 {
						t.Fatalf("confirmed terminal must supersede loss delivery, got %d reporter calls", reportCalls)
					}
					requireNamedLossState(t, observation, "superseded")
				} else {
					requireNamedLossState(t, observation, "confirmed")
					if reportCalls != 1 {
						t.Fatalf("unconfirmed terminal did not yield to loss delivery, got %d reporter calls", reportCalls)
					}
				}
			})
		})
	}
}

func requireNamedLossState(t *testing.T, observation RunObservation, want RunLossReportState) *RunLossDisposition {
	t.Helper()
	disposition := observation.Loss
	if disposition == nil {
		t.Fatalf("RunObservation has no loss disposition, want %q", want)
	}
	if disposition.Reported != want {
		t.Fatalf("loss disposition reported=%q, want %q", disposition.Reported, want)
	}
	return disposition
}

func TestRunOnceBuiltinLossStillReportsAtLatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reported := make(chan struct{})
		backend := &runLossTestBackend{report: func(context.Context, executor.LeaseLoss) error {
			close(reported)
			return nil
		}}
		engine := workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			ctx.Value(leaseHandleKey{}).(*LeaseHandle).Lose(executor.LeaseLossExpired, nil)
			synctest.Wait()
			select {
			case <-reported:
			default:
				t.Error("built-in reporter did not run while the engine was active")
			}
			return gate.StageOutput{}, nil
		})
		lease := terminalLease()
		lease.Workflow = nil
		lease.LeaseTimeout = 5 * time.Minute
		runner := NewRunOnceExecutor(RunOnceConfig{
			Reporter: backend, Provisioner: &wfMockProvisioner{rootDir: t.TempDir()},
			EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
		})
		observation, err := runner.RunOnce(t.Context(), RunInput{
			Lease: *lease, Authority: backend, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational",
		})
		if !errors.Is(err, executor.ErrLeaseLost) {
			t.Fatalf("built-in run did not encounter lease loss: %v", err)
		}
		if observation.Loss != nil {
			t.Fatal("built-in run returned a named loss disposition")
		}
	})
}

// sameLeaseLoss compares loss identity through the binding's identity Equal.
func sameLeaseLoss(a, b executor.LeaseLoss) bool {
	return executor.LeaseBinding{ExecutionID: a.ExecutionID, TaskID: a.TaskID, Lease: a.Lease}.Equal(
		executor.LeaseBinding{ExecutionID: b.ExecutionID, TaskID: b.TaskID, Lease: b.Lease}) &&
		a.Reason == b.Reason && a.ObservedAt.Equal(b.ObservedAt)
}
