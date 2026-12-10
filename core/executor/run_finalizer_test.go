package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
)

type terminalAdmissionFunc func(context.Context, PreparedOutcome, time.Time) (TerminalDelivery, error)

func (a terminalAdmissionFunc) Prepare(ctx context.Context, outcome PreparedOutcome, deadline time.Time) (TerminalDelivery, error) {
	return a(ctx, outcome, deadline)
}

func finalizerRuntimeCase(t *testing.T, path string) (*runnerContractFixture, *RunnerRuntime, string) {
	t.Helper()
	f := newRunnerContractFixture(t)
	f.lease.Contract.RevisionBudget = 0
	kind := "fail"
	switch path {
	case "complete":
		kind = "complete"
	case "timeout":
		f.lease.Contract.ExecutionTimeout = time.Millisecond
		f.engine.fn = func(ctx context.Context, _ TaskLease) (gate.StageOutput, error) {
			<-ctx.Done()
			return gate.StageOutput{}, ctx.Err()
		}
	case "ack":
		f.source.ackErr = errors.New("ack failed")
	case "provision", "partial_provision":
		f.prov.err = errors.New("provision failed")
		f.prov.partial = path == "partial_provision"
	case "engine":
		f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) {
			return gate.StageOutput{}, errors.New("engine failed")
		}
	case "credential":
		f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) {
			err := os.WriteFile(filepath.Join(f.prov.root, "credential"), []byte("finalizer-secret"), 0600)
			return gate.StageOutput{}, err
		}
	case "progress_refused", "progress_unavailable":
		f.lease.Contract.RevisionBudget = 2
		outcome := ProgressReportRefused
		if path == "progress_unavailable" {
			outcome = ProgressReportUnavailable
		}
		f.source.progressErr = &ProgressReportError{Outcome: outcome, Err: errors.New("progress rejected")}
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
	case "gate_fail":
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, errors.New("invalid gate evidence") }
	case "human", "budget":
		kind = "escalate"
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) {
			r := runnerContractReject()
			if path == "human" {
				r.Annotations = []any{stubEscalationPolicy{question: "Choose"}}
			}
			return r, nil
		}
	case "unavailable":
		kind = "escalate"
		f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return nil, runnerContractUnavailable() }
	default:
		t.Fatalf("unknown matrix path %s", path)
	}
	r := f.runtime(false, nil)
	if path == "human" {
		r.SetEscalationClassifier(stubEscalationClassifier{})
	}
	if path == "credential" {
		r.SetSecurityPolicy(&SecurityPolicy{Credentials: map[string]string{"TOKEN": "finalizer-secret"}})
	}
	return f, r, kind
}

var finalizerOutcomePaths = []string{"complete", "timeout", "ack", "provision", "partial_provision", "engine", "credential", "progress_refused", "progress_unavailable", "gate_fail", "human", "budget", "unavailable"}

func TestRunnerRuntimeFinalizerOutcomeMatrix(t *testing.T) {
	for _, path := range finalizerOutcomePaths {
		for _, arm := range []string{"accepted", "refused", "unknown", "denied", "audit_recovery"} {
			t.Run(path+"/"+arm, func(t *testing.T) {
				f, r, kind := finalizerRuntimeCase(t, path)
				cause := errors.New("terminal submission refused")
				if arm == "unknown" {
					cause = errors.New("remote commit; acknowledgment lost")
					f.source.commitBeforeError = true
				}
				if arm == "refused" || arm == "unknown" {
					switch kind {
					case "complete":
						f.source.completeErr = cause
					case "fail":
						f.source.failErr = cause
					case "escalate":
						f.source.escalateErr = cause
					}
				}
				if arm == "denied" {
					r.SetTerminalAdmission(runnerContractAdmission{err: cause})
				}
				auditPath := kind == "complete" || kind == "escalate" || path == "gate_fail" || strings.HasPrefix(path, "progress_")
				if arm == "audit_recovery" && auditPath {
					f.source.auditErr = cause
				}
				err := r.Run(context.Background())
				noReport := arm == "denied" || arm == "audit_recovery" && auditPath
				if noReport {
					f.trace.wantReports(t)
					if err == nil || f.store.deleteCount != 0 {
						t.Fatalf("zero-report recovery advanced: %v", err)
					}
					return
				}
				if !slices.Equal(f.trace.reports(), []string{kind}) {
					t.Fatalf("terminal reports = %v, want exactly one %s", f.trace.reports(), kind)
				}
				if arm == "refused" || arm == "unknown" {
					var terminal *TerminalReportError
					if !errors.As(err, &terminal) || string(terminal.Report) != kind || !errors.Is(err, cause) {
						t.Fatalf("selected report lost refusal cause: %v", err)
					}
					if f.store.deleteCount != 0 || f.store.get(f.lease.TaskID) == nil || slices.Contains(f.trace.snapshot(), "cleanup") {
						t.Fatal("unconfirmed delivery destroyed recovery")
					}
					expectedCommitted := 0
					if arm == "unknown" {
						expectedCommitted = 1
					}
					if len(f.source.committed) != expectedCommitted {
						t.Fatal("unknown acknowledgment changed remote commit trace")
					}
				} else {
					switch path {
					case "complete":
						if err != nil {
							t.Fatal(err)
						}
					case "timeout":
						if !errors.Is(err, ErrExecutionTimeout) {
							t.Fatal(err)
						}
					default:
						runnerContractHandled(t, err)
					}
					if kind == "escalate" && (f.engine.calls != 1 || f.gates.calls != 1) {
						t.Fatal("ordinary work after escalation")
					}
					if len(f.source.committed) != 1 {
						t.Fatal("accepted outcome lacks acknowledgment")
					}
				}
			})
		}
	}
}
func TestRunFinalizerRepeatedEntry(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprint(refused), func(t *testing.T) {
			source := &reportTestSource{}
			cause := errors.New("remote commit; acknowledgment lost")
			if refused {
				source.completeErr = cause
			}
			f := NewRunFinalizer(context.Background(), RunFinalizerConfig{Lease: newTestLease(), Source: source})
			first := f.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true, Artifacts: []string{"original"}}}})
			for range 3 {
				next := f.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate}, AcceptedResult: errors.New("different outcome")})
				if next != first {
					t.Fatal("repeated entry replaced the first receipt")
				}
			}
			if !slices.Equal(source.calls, []string{"complete"}) {
				t.Fatal("unconfirmed delivery submitted another terminal report")
			}
			if f.TerminalOutcomeLatch().Snapshot().ConfirmationTransitions != map[bool]uint64{false: 1, true: 0}[refused] {
				t.Fatal("outcome confirmation was not set exactly once")
			}
		})
	}
}
func TestRunFinalizerConcurrentEntry(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	source := &MockTaskSource{CompleteFn: func(context.Context, string, RunResult) error { calls.Add(1); close(entered); <-release; return nil }, FailFn: func(context.Context, string, string) error { calls.Add(1); return nil }, EscalateFn: func(context.Context, string, EscalationEvent) error { calls.Add(1); return nil }}
	f := NewRunFinalizer(context.Background(), RunFinalizerConfig{Lease: newTestLease(), Source: source})
	results := make(chan error, 12)
	go func() {
		results <- f.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}})
	}()
	<-entered
	for range 11 {
		go func() {
			results <- f.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportFail}, AcceptedResult: errors.New("different")})
		}()
	}
	close(release)
	for range 12 {
		if err := <-results; err != nil {
			t.Fatal("concurrent entry replaced first outcome", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("concurrent finalization submitted multiple reports")
	}
}
func TestRunFinalizerReportContexts(t *testing.T) {
	for _, kind := range []TerminalReportKind{TerminalReportComplete, TerminalReportFail, TerminalReportEscalate} {
		for _, arm := range []string{"standalone", "prepared", "short_deadline", "cancel_before", "expired", "freeze"} {
			t.Run(string(kind)+"/"+arm, func(t *testing.T) {
				binding := LeaseBinding{TaskID: "report", ExecutionID: "run", Lease: LeaseRef{Token: "captured", Generation: "generation"}}
				type valueKey struct{}
				ctx, cancel := context.WithCancel(context.WithValue(WithLeaseBinding(context.Background(), binding), valueKey{}, "value"))
				defer cancel()
				var independent time.Time
				if arm == "short_deadline" {
					independent = time.Now().Add(time.Second)
					var release context.CancelFunc
					ctx, release = context.WithDeadline(ctx, independent)
					defer release()
				}
				if arm == "expired" {
					var release context.CancelFunc
					ctx, release = context.WithDeadline(ctx, time.Now().Add(-time.Second))
					defer release()
				}
				if arm == "cancel_before" {
					cancel()
				}
				attempts, prepares, publishes := 0, 0, 0
				var frozenDeadline time.Time
				artifacts := []string{"original"}
				options := []string{"original"}
				metadata := map[string]string{"note": "original"}
				spec := []byte(`{"a":1}`)
				observe := func(reportCtx context.Context, payload TerminalPayload) error {
					attempts++
					deadline, ok := reportCtx.Deadline()
					if !ok {
						t.Error("terminal report has no deadline")
					} else if time.Until(deadline) <= 0 || time.Until(deadline) > TerminalDrainBudget {
						t.Error("terminal report deadline exceeds drain budget")
					}
					if !independent.IsZero() && deadline.After(independent) {
						t.Error("terminal window deadline refreshed")
					}
					if !frozenDeadline.IsZero() && deadline.After(frozenDeadline) {
						t.Error("prepared deadline was extended")
					}
					got, ok := LeaseBindingFromContext(reportCtx)
					if !ok || !got.Equal(binding) || reportCtx.Value(valueKey{}) != "value" {
						t.Error("report lost captured binding or values")
					}
					cancel()
					if reportCtx.Err() != nil {
						t.Error("prepared report inherited shutdown cancellation")
					}
					if arm == "freeze" {
						if kind == TerminalReportComplete && payload.Result.Artifacts[0] != "original" {
							t.Error("completion payload changed after admission")
						}
						if kind == TerminalReportEscalate && (payload.Event.Options[0] != "original" || payload.Event.Metadata["note"] != "original" || string(payload.Event.TaskSpec) != `{"a":1}`) {
							t.Error("event payload changed after admission")
						}
					}
					return nil
				}
				source := &MockTaskSource{CompleteFn: func(ctx context.Context, _ string, result RunResult) error {
					return observe(ctx, TerminalPayload{Kind: kind, Result: result})
				}, FailFn: func(ctx context.Context, _, reason string) error {
					return observe(ctx, TerminalPayload{Kind: kind, Reason: reason})
				}, EscalateFn: func(ctx context.Context, _ string, event EscalationEvent) error {
					return observe(ctx, TerminalPayload{Kind: kind, Event: event})
				}}
				config := RunFinalizerConfig{Lease: TaskLease{TaskID: binding.TaskID, LeaseToken: binding.Lease.Token, LeaseGeneration: binding.Lease.Generation, ExecutionID: binding.ExecutionID}, Source: source}
				if arm == "prepared" || arm == "freeze" {
					config.Admission = terminalAdmissionFunc(func(ctx context.Context, _ PreparedOutcome, deadline time.Time) (TerminalDelivery, error) {
						prepares++
						frozenDeadline = deadline
						if arm == "freeze" {
							artifacts[0] = "changed"
							options[0] = "changed"
							metadata["note"] = "changed"
							spec[5] = '2'
						}
						reportCtx, release := context.WithDeadline(context.WithoutCancel(ctx), deadline)
						t.Cleanup(release)
						cancel()
						return &finalizerTestDelivery{ctx: reportCtx, publish: func(error) { publishes++ }}, nil
					})
				}
				f := NewRunFinalizer(ctx, config)
				payload := TerminalPayload{Kind: kind, Result: RunResult{Success: true, Artifacts: artifacts}, Reason: "selected", Event: EscalationEvent{Options: options, Metadata: metadata, TaskSpec: spec}}
				result := f.Finalize(ctx, Finalization{Payload: payload})
				again := f.Finalize(ctx, Finalization{Payload: payload})
				if arm == "cancel_before" || arm == "expired" {
					if result == nil || attempts != 0 || prepares != 0 {
						t.Fatal("cancellation before readiness reported")
					}
				} else {
					if result != nil || again != nil || attempts != 1 {
						t.Fatalf("bounded finalization: %v / %v attempts=%d", result, again, attempts)
					}
					if config.Admission != nil && (prepares != 1 || publishes != 1) {
						t.Fatal("terminal readiness or receipt repeated")
					}
				}
			})
		}
	}
}

type finalizerTestDelivery struct {
	ctx     context.Context
	publish func(error)
}

func (d *finalizerTestDelivery) Context() context.Context                 { return d.ctx }
func (d *finalizerTestDelivery) Bind(ctx context.Context) context.Context { return ctx }
func (d *finalizerTestDelivery) Publish(err error)                        { d.publish(err) }

func TestRunFinalizerRetentionOrder(t *testing.T) {
	for _, managed := range []bool{false, true} {
		for _, arm := range []string{"complete", "fail", "escalate", "delete_failure", "refused", "unknown", "stop", "disposition_failure", "no_store"} {
			t.Run(fmt.Sprintf("managed=%t/%s", managed, arm), func(t *testing.T) {
				f := newRunnerContractFixture(t)
				ws, err := f.prov.Provision(context.Background(), ProvisionOptsFromLease(f.lease))
				if err != nil {
					t.Fatal(err)
				}
				var provisioner Provisioner = f.prov
				dispositionErr := errors.New("disposition refused")
				if managed {
					provisioner = &finalizerDispositionProvisioner{runnerContractProvisioner: f.prov, err: map[bool]error{true: dispositionErr}[arm == "disposition_failure"]}
				}
				var store CheckpointStore = f.store
				if arm == "no_store" {
					store = nil
				}
				if arm == "delete_failure" {
					f.store.deleteErr = errors.New("delete refused")
				}
				if arm == "refused" || arm == "unknown" {
					f.source.completeErr = errors.New("unknown acknowledgment")
					f.source.commitBeforeError = arm == "unknown"
				}
				finalizer := NewRunFinalizer(context.Background(), RunFinalizerConfig{Lease: f.lease, Source: f.source, Provisioner: provisioner, Checkpoints: store})
				finalizer.SetWorkspace(ws)
				kind := TerminalReportComplete
				if arm == "fail" {
					kind = TerminalReportFail
				}
				if arm == "escalate" {
					kind = TerminalReportEscalate
				}
				if arm == "stop" {
					_ = finalizer.Stop(context.Background(), context.Canceled)
				} else {
					_ = finalizer.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: kind}})
				}
				shouldClean := arm == "complete" || arm == "fail" || arm == "no_store" || arm == "disposition_failure" && !managed
				cleaned := slices.Contains(f.trace.snapshot(), "cleanup")
				if arm == "escalate" && cleaned {
					t.Fatal("inspection escalation invoked cleanup")
				}
				if shouldClean != cleaned {
					t.Fatalf("cleanup after refused disposition or before checkpoint clearance: clean=%t trace=%v", cleaned, f.trace.snapshot())
				}
				_, statErr := os.Stat(filepath.Join(f.prov.root, "evidence"))
				if cleaned != os.IsNotExist(statErr) {
					t.Fatal("physical recovery evidence disagrees with disposition")
				}
				if cleaned {
					if store != nil {
						f.trace.before(t, string(kind), "delete")
						f.trace.before(t, "delete", "cleanup")
					}
					if managed {
						f.trace.before(t, "disposition:"+WorktreeCleanupReady, "cleanup")
					}
				} else if arm != "escalate" && arm != "disposition_failure" && f.store.get(f.lease.TaskID) == nil {
					t.Fatal("held outcome removed valid checkpoint")
				}
			})
		}
	}
}

type finalizerDispositionProvisioner struct {
	*runnerContractProvisioner
	err error
}

func (p *finalizerDispositionProvisioner) RecordWorkspaceDisposition(_ context.Context, _ *Workspace, value string) error {
	p.trace.add("disposition:" + value)
	return p.err
}

func TestRunFinalizerConfirmedOutcomeLossSources(t *testing.T) {
	for _, path := range finalizerOutcomePaths {
		for _, source := range []string{"context_cancel", "guard", "cleanup"} {
			t.Run(path+"/"+source, func(t *testing.T) {
				f, runtime, _ := finalizerRuntimeCase(t, path)
				var loss error
				ctx, cancel := context.WithCancelCause(WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error { return loss }}))
				defer cancel(nil)
				accepted := runtime.Run(ctx)
				if path == "complete" && accepted != nil || path != "complete" && !ConfirmedOutcomePrecedesLoss(accepted) {
					t.Fatalf("outcome did not acknowledge: %v", accepted)
				}
				reports := f.trace.reports()
				deletes := f.store.deleteCount
				late := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossHeartbeatRefused}}
				if source == "context_cancel" {
					cancel(late)
				} else {
					loss = late
				}
				resolved := runtime.finalizer.FinishRun(ctx, late)
				if errors.Is(resolved, ErrLeaseLost) || path == "complete" && resolved != nil || path == "timeout" && !errors.Is(resolved, ErrExecutionTimeout) || path != "complete" && path != "timeout" && !isHandledOutcome(resolved) {
					t.Fatalf("confirmed outcome overwritten by late loss: %v", resolved)
				}
				if !slices.Equal(reports, f.trace.reports()) || deletes != f.store.deleteCount {
					t.Fatal("late loss repeated terminal effects")
				}
			})
		}
	}
}
func TestTerminalOutcomeLatchArbitration(t *testing.T) {
	binding := LeaseBinding{TaskID: "owner", Lease: LeaseRef{Token: "token", Generation: "generation"}}
	for _, confirmed := range []bool{false, true} {
		t.Run(fmt.Sprint(confirmed), func(t *testing.T) {
			owner := NewTerminalOutcomeLatch(binding)
			if err := owner.BeginReport(TerminalReportComplete, TerminalReportFacts{Active: true}); err != nil {
				t.Fatal(err)
			}
			if confirmed {
				for range 3 {
					if _, err := owner.Acknowledge(TerminalReportFacts{Settling: true}); err != nil {
						t.Fatal(err)
					}
				}
			}
			cause := errors.New("original refusal")
			late := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossHeartbeatRefused}, Err: cause}
			won := owner.ObserveLoss(late, false)
			if won == confirmed {
				t.Fatal("confirmation/loss arbitration changed")
			}
			snapshot := owner.Snapshot()
			if confirmed {
				if snapshot.ConfirmationTransitions != 1 || snapshot.Diagnostics != 1 || snapshot.Loss != nil || !owner.CanCleanup() {
					t.Fatal("confirmation did not latch once")
				}
			} else if !errors.Is(owner.LossError(), cause) || owner.CanCleanup() {
				t.Fatal("preconfirmation loss lost cause or admitted cleanup")
			}
		})
	}
}
