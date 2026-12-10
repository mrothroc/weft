package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
)

type lossAuditGate struct {
	run func(context.Context) (*gate.RunResult, error)
}

func (g lossAuditGate) RunGates(ctx context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	return g.run(ctx)
}

type lossAuditEngine struct {
	run func(context.Context) (gate.StageOutput, error)
}

func (e lossAuditEngine) Execute(ctx context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	return e.run(ctx)
}

type lossAuditGuard struct{ check func() error }

func (g lossAuditGuard) LossError() error { return g.check() }

func TestRuntimeRetryGateLossStopsDisposition(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "typed_refusal", true: "cancelled_retry"}[cancelled], func(t *testing.T) {
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossOwnerMismatch}}
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			source := &reportTestSource{}
			prov := &reportTestProvisioner{root: t.TempDir()}
			calls := 0
			gates := lossAuditGate{run: func(context.Context) (*gate.RunResult, error) {
				calls++
				if calls == 1 {
					return nil, context.DeadlineExceeded
				}
				if cancelled {
					cancel(lost)
					return nil, errors.New("evaluator unavailable")
				}
				return nil, lost
			}}
			rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, gates, source)
			rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
			store := newMockCheckpointStore()
			rt.SetCheckpointStore(store)
			err := rt.Run(ctx)
			if !errors.Is(err, ErrLeaseLost) || source.records != 0 || len(source.calls) != 0 || store.deleteCount != 0 || prov.cleaned {
				t.Fatalf("retry gate loss admitted disposition writes: err=%v audits=%d reports=%v deletes=%d cleanup=%v", err, source.records, source.calls, store.deleteCount, prov.cleaned)
			}
			if calls != 2 {
				t.Fatalf("test did not reach retried gate: calls=%d", calls)
			}
		})
	}
}

func TestRuntimeDeferredProgressLossPreservesRecovery(t *testing.T) {
	for _, sticky := range []bool{false, true} {
		t.Run(map[bool]string{false: "returned_loss", true: "captured_loss"}[sticky], func(t *testing.T) {
			// Admission is the explicit boundary after progress classification.
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
			armed, admitted := false, false
			var loss error
			guard := lossAuditGuard{check: func() error { return loss }}
			ctx := WithLeaseLossGuard(context.Background(), guard)
			source := &lossAuditSource{reportTestSource: reportTestSource{stubTaskSource: stubTaskSource{progressErr: &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("refused")}}}, progress: func() { armed = true }}
			prov := &reportTestProvisioner{root: t.TempDir()}
			lease := newTestLease()
			lease.Contract.RevisionBudget = 2
			rt := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{results: []gate.RunResult{{Accepted: false}}}, source)
			rt.SetTerminalAdmission(terminalAdmissionFunc(func(_ context.Context, outcome PreparedOutcome, _ time.Time) (TerminalDelivery, error) {
				if !armed || len(outcome.Reports) != 1 || outcome.Reports[0].Kind != TerminalReportFail {
					t.Fatal("terminal admission did not follow classified progress failure")
				}
				admitted = true
				if sticky {
					loss = lost
				}
				return nil, lost
			}))
			store := newMockCheckpointStore()
			rt.SetCheckpointStore(store)
			if err := store.SaveCheckpoint(context.Background(), BuildGateCheckpoint(GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, WorkspacePath: prov.root})); err != nil {
				t.Fatal(err)
			}
			err := rt.Run(ctx)
			if !admitted || !errors.Is(err, ErrLeaseLost) || len(source.calls) != 0 || store.deleteCount != 0 || prov.cleaned || store.get(lease.TaskID) == nil {
				t.Fatalf("deferred progress loss destroyed recovery: err=%v reports=%v deletes=%d cleanup=%v", err, source.calls, store.deleteCount, prov.cleaned)
			}
		})
	}
}

func TestRuntimeDetachedTerminalContextsRetainLeaseBinding(t *testing.T) {
	lease := newTestLease()
	binding := LeaseBinding{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
	for _, path := range []string{"fail_gate", "human_review", "budget"} {
		for _, early := range []bool{false, true} {
			t.Run(path+"/cancel_before_readiness="+map[bool]string{false: "false", true: "true"}[early], func(t *testing.T) {
				parent, cancel := context.WithCancel(WithLeaseBinding(context.Background(), binding))
				defer cancel()
				if early {
					cancel()
				}
				reports, prepares := 0, 0
				check := func(ctx context.Context) {
					reports++
					got, ok := LeaseBindingFromContext(ctx)
					if !ok || !got.Equal(binding) || ctx.Err() != nil {
						t.Error("detached terminal report lost binding or cancellation independence")
					}
				}
				source := &lossAuditBindingSource{MockTaskSource: &MockTaskSource{FailFn: func(ctx context.Context, _, _ string) error { check(ctx); return nil }, EscalateFn: func(ctx context.Context, _ string, _ EscalationEvent) error { check(ctx); return nil }}}
				rt := NewRunnerRuntime(lease, &stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, source)
				rt.SetTerminalAdmission(terminalAdmissionFunc(func(ctx context.Context, _ PreparedOutcome, deadline time.Time) (TerminalDelivery, error) {
					prepares++
					reportCtx, stop := context.WithDeadline(context.WithoutCancel(ctx), deadline)
					t.Cleanup(stop)
					cancel()
					return &finalizerTestDelivery{ctx: reportCtx, publish: func(error) {}}, nil
				}))
				if path == "fail_gate" {
					_ = rt.failGate(parent, "gate failed")
				} else {
					rt.gateRunner = &stubGateRunner{results: []gate.RunResult{{Accepted: false, Annotations: []any{stubEscalationPolicy{}}}}}
					if path == "human_review" {
						rt.SetEscalationClassifier(stubEscalationClassifier{})
					}
					rt.lease.Contract.RevisionBudget = 0
					rt.revisionBudget = NewRevisionBudget(0)
					_ = rt.Run(parent)
				}
				want := 1
				if early {
					want = 0
				}
				if reports != want || prepares != want {
					t.Fatalf("readiness reports=%d prepares=%d want=%d", reports, prepares, want)
				}
			})
		}
	}
}

type lossAuditBindingSource struct{ *MockTaskSource }

func (s *lossAuditBindingSource) RecordGateEvaluation(context.Context, GateEvaluationRecord) error {
	return nil
}

type lossAuditSource struct {
	reportTestSource
	progress func()
	audit    func()
}

func (s *lossAuditSource) Progress(ctx context.Context, token string, pct int, message string) error {
	if s.progress != nil {
		s.progress()
	}
	return s.reportTestSource.Progress(ctx, token, pct, message)
}
func (s *lossAuditSource) RecordGateEvaluation(ctx context.Context, record GateEvaluationRecord) error {
	if s.audit != nil {
		s.audit()
	}
	return s.reportTestSource.RecordGateEvaluation(ctx, record)
}

func TestRuntimeRetryBackoffLossStopsNextInvocation(t *testing.T) {
	for _, path := range []string{"engine", "gate"} {
		t.Run(path, func(t *testing.T) {
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
			var loss error
			ctx := WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error { return loss }})
			source := &reportTestSource{}
			prov := &reportTestProvisioner{root: t.TempDir()}
			calls := 0
			engine := RuntimeEngine(&stubEngine{})
			gates := GateRunnerIface(&stubGateRunner{})
			if path == "engine" {
				engine = lossAuditEngine{run: func(context.Context) (gate.StageOutput, error) {
					calls++
					return gate.StageOutput{}, errors.New("529 overloaded")
				}}
			} else {
				gates = lossAuditGate{run: func(context.Context) (*gate.RunResult, error) { calls++; return nil, context.DeadlineExceeded }}
			}
			rt := NewRunnerRuntime(newTestLease(), prov, engine, gates, source)
			store := newMockCheckpointStore()
			rt.SetCheckpointStore(store)
			rt.retryWaitFunc = func(context.Context, time.Duration) error { loss = lost; return nil }
			err := rt.Run(ctx)
			if !errors.Is(err, ErrLeaseLost) || calls != 1 || len(source.calls) != 0 || source.records != 0 || store.deleteCount != 0 || prov.cleaned {
				t.Fatalf("retry backoff loss continued execution: err=%v calls=%d reports=%v audits=%d deletes=%d cleanup=%v", err, calls, source.calls, source.records, store.deleteCount, prov.cleaned)
			}
		})
	}
}
func TestRuntimeAuditLossStopsTerminalReports(t *testing.T) {
	for _, cause := range []error{errors.New("gate failed"), &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("unavailable")}} {
		t.Run(cause.Error(), func(t *testing.T) {
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
			var loss error
			ctx := WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error { return loss }})
			source := &lossAuditSource{audit: func() { loss = lost }}
			prov := &reportTestProvisioner{root: t.TempDir()}
			rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{err: cause}, source)
			store := newMockCheckpointStore()
			rt.SetCheckpointStore(store)
			err := rt.Run(ctx)
			if !errors.Is(err, ErrLeaseLost) || source.records != 1 || len(source.calls) != 0 || store.deleteCount != 0 || prov.cleaned {
				t.Fatalf("audit-time loss continued terminal reporting: err=%v reports=%v deletes=%d cleanup=%v", err, source.calls, store.deleteCount, prov.cleaned)
			}
		})
	}
}

func TestRuntimeLostRecoveryHelpersDoNotWrite(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	ctx := WithLeaseLossGuard(context.Background(), capturedLossGuard{lost})
	prov := &reportTestProvisioner{root: t.TempDir()}
	source := &reportTestSource{}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{}, source)
	rt.workspace = &Workspace{RootDir: prov.root}
	store := newMockCheckpointStore()
	rt.SetCheckpointStore(store)
	rt.saveCheckpoint(ctx, gate.StageOutput{})
	rt.saveGateRetryCheckpoint(ctx, gate.StageOutput{}, 1)
	rt.ensureFinalizer(ctx)
	_ = rt.finalizer.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}})
	if store.saveCount != 0 || store.deleteCount != 0 || prov.cleaned {
		t.Fatalf("lost recovery helper mutated material: saves=%d deletes=%d cleanup=%v", store.saveCount, store.deleteCount, prov.cleaned)
	}
}
func TestRuntimeTerminalLossRetainsRecovery(t *testing.T) {
	for _, path := range []string{"complete", "fail", "escalate"} {
		t.Run(path, func(t *testing.T) {
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossOwnerMismatch}}
			source := &reportTestSource{}
			prov := &reportTestProvisioner{root: t.TempDir()}
			gates := &stubGateRunner{}
			switch path {
			case "complete":
				source.completeErr = lost
			case "fail":
				source.failErr = lost
				gates.err = errors.New("bad gate")
			case "escalate":
				source.escalateErr = lost
				gates.results = []gate.RunResult{{Accepted: false}}
			}
			lease := newTestLease()
			lease.Contract.RevisionBudget = 0
			rt := NewRunnerRuntime(lease, prov, &stubEngine{}, gates, source)
			store := newMockCheckpointStore()
			rt.SetCheckpointStore(store)
			if err := store.SaveCheckpoint(context.Background(), BuildGateCheckpoint(GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, WorkspacePath: prov.root})); err != nil {
				t.Fatal(err)
			}
			err := rt.Run(context.Background())
			var terminal *TerminalReportError
			if !errors.As(err, &terminal) || !errors.Is(err, ErrLeaseLost) || store.deleteCount != 0 || prov.cleaned || store.get(lease.TaskID) == nil {
				t.Fatalf("terminal loss destroyed recovery or classification: err=%v reports=%v deletes=%d cleanup=%v", err, source.calls, store.deleteCount, prov.cleaned)
			}
		})
	}
}
func TestRuntimeHumanAndBudgetLossPreservesRecovery(t *testing.T) {
	for _, reason := range []string{EscalationReasonHumanReviewRequest, EscalationReasonBudgetExhausted} {
		t.Run(reason, func(t *testing.T) {
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
			source := &reportTestSource{}
			prov := &reportTestProvisioner{root: t.TempDir()}
			gates := lossAuditGate{run: func(context.Context) (*gate.RunResult, error) {
				return &gate.RunResult{Accepted: false, Annotations: []any{stubEscalationPolicy{}}}, nil
			}}
			rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, gates, source)
			rt.lease.Contract.RevisionBudget = 0
			rt.revisionBudget = NewRevisionBudget(0)
			ctx := WithLeaseLossGuard(context.Background(), capturedLossGuard{lost})
			// Test the escalation seam with an already observed loss, independently of
			// Run's gate-result check; both callers share this reporting helper.
			err := rt.escalateForHumanReview(ctx, reason, "", nil, nil)
			if !errors.Is(err, ErrLeaseLost) || len(source.calls) != 0 || prov.cleaned {
				t.Fatalf("lost escalation submitted report: err=%v reports=%v", err, source.calls)
			}
		})
	}
}

func TestRuntimeStartsLostWithoutAcknowledgment(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	ctx := WithLeaseLossGuard(context.Background(), capturedLossGuard{lost})
	source := &reportTestSource{}
	prov := &stubProvisioner{}
	engine := &stubEngine{}
	rt := NewRunnerRuntime(newTestLease(), prov, engine, &stubGateRunner{}, source)
	err := rt.Run(ctx)
	if !errors.Is(err, ErrLeaseLost) || source.acked || prov.provisioned || engine.callCount != 0 {
		t.Fatalf("lost start admitted execution: err=%v ack=%v provision=%v engines=%d", err, source.acked, prov.provisioned, engine.callCount)
	}
}
func TestReportProgressCapturedLossDoesNotWrite(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	calls := 0
	source := &MockTaskSource{ProgressFn: func(context.Context, string, int, string) error { calls++; return nil }}
	err := ReportProgress(WithLeaseLossGuard(context.Background(), capturedLossGuard{lost}), source, "token", 10, "update")
	if !errors.Is(err, ErrLeaseLost) || calls != 0 {
		t.Fatalf("captured loss admitted progress write: err=%v calls=%d", err, calls)
	}
}

type lossOnCheckpointSave struct {
	*mockCheckpointStore
	onSave func()
}

func (s lossOnCheckpointSave) SaveCheckpoint(ctx context.Context, cp GateCheckpoint) error {
	err := s.mockCheckpointStore.SaveCheckpoint(ctx, cp)
	s.onSave()
	return err
}
func TestRuntimeCheckpointLossStopsCompletion(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	var loss error
	ctx := WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error { return loss }})
	source := &reportTestSource{}
	prov := &reportTestProvisioner{root: t.TempDir()}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{}, source)
	store := newMockCheckpointStore()
	rt.SetCheckpointStore(lossOnCheckpointSave{store, func() { loss = lost }})
	err := rt.Run(ctx)
	if !errors.Is(err, ErrLeaseLost) || len(source.calls) != 0 || store.deleteCount != 0 || prov.cleaned || store.get(rt.lease.TaskID) == nil {
		t.Fatalf("checkpoint-time loss continued completion: err=%v reports=%v deletes=%d cleanup=%v", err, source.calls, store.deleteCount, prov.cleaned)
	}
}
func TestRuntimeLossAtSelectedTerminalReport(t *testing.T) {
	for _, path := range []string{"budget", "ack_failure"} {
		for _, arm := range []string{"before_admission", "accepted", "refused"} {
			t.Run(path+"/"+arm, func(t *testing.T) {
				cause := errors.New("original ownership refusal")
				lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}, Err: cause}
				var loss error
				ctx := WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error { return loss }})
				fails, escalations := 0, 0
				selected := "fail"
				if path == "budget" {
					selected = "escalate"
				}
				onReport := func() error {
					loss = lost
					if arm == "refused" {
						return lost
					}
					return nil
				}
				source := &MockTaskSource{AckTaskFn: func(context.Context, string) error {
					if path == "ack_failure" {
						return errors.New("ack refused")
					}
					return nil
				}, FailFn: func(context.Context, string, string) error { fails++; return onReport() }, EscalateFn: func(context.Context, string, EscalationEvent) error { escalations++; return onReport() }}
				prov := &reportTestProvisioner{root: t.TempDir()}
				marker := filepath.Join(prov.root, "evidence")
				if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
				rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{results: []gate.RunResult{{Accepted: false}}}, struct {
					TaskSource
					GateEvaluationRecorder
				}{source, &optionRecordingTaskSource{}})
				rt.lease.Contract.RevisionBudget = 0
				rt.revisionBudget = NewRevisionBudget(0)
				store := newMockCheckpointStore()
				rt.SetCheckpointStore(store)
				if err := store.SaveCheckpoint(ctx, BuildGateCheckpoint(GateCheckpointParams{TaskID: rt.lease.TaskID, WorkspacePath: prov.root})); err != nil {
					t.Fatal(err)
				}
				if arm == "before_admission" {
					rt.SetTerminalAdmission(terminalAdmissionFunc(func(context.Context, PreparedOutcome, time.Time) (TerminalDelivery, error) {
						loss = lost
						return nil, lost
					}))
				}
				err := rt.Run(ctx)
				wantFail, wantEscalate := 0, 0
				if arm != "before_admission" {
					if selected == "fail" {
						wantFail = 1
					} else {
						wantEscalate = 1
					}
				}
				if fails != wantFail || escalations != wantEscalate || store.deleteCount != 0 || store.get(rt.lease.TaskID) == nil || prov.cleaned {
					t.Fatalf("selected-report loss changed recovery: err=%v fails=%d escalations=%d deletes=%d", err, fails, escalations, store.deleteCount)
				}
				if _, statErr := os.Stat(marker); statErr != nil {
					t.Fatal("selected-report loss removed recovery evidence")
				}
				if arm == "accepted" {
					if !isHandledOutcome(err) || errors.Is(err, ErrLeaseLost) {
						t.Fatalf("accepted report overwritten by loss: %v", err)
					}
				} else {
					if !errors.Is(err, ErrLeaseLost) || !errors.Is(err, cause) {
						t.Fatalf("loss lost typed cause: %v", err)
					}
					if arm == "refused" {
						var terminal *TerminalReportError
						if !errors.As(err, &terminal) || string(terminal.Report) != selected {
							t.Fatalf("selected refusal lost envelope: %v", err)
						}
					}
				}
			})
		}
	}
}

func TestRuntimeLostTimeoutDoesNotReport(t *testing.T) {
	source := &reportTestSource{}
	prov := &reportTestProvisioner{root: t.TempDir()}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{}, source)
	err := rt.handleExecutionTimeout(WithLeaseLossGuard(context.Background(), capturedLossGuard{&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}}))
	if !errors.Is(err, ErrLeaseLost) || len(source.calls) != 0 || prov.cleaned {
		t.Fatalf("lost timeout reported or cleaned: err=%v reports=%v", err, source.calls)
	}
}

func TestRuntimeProgressTerminalLossPreservesRecovery(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossOwnerMismatch}}
	source := &reportTestSource{stubTaskSource: stubTaskSource{progressErr: &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("progress refused")}, failErr: lost}}
	prov := &reportTestProvisioner{root: t.TempDir()}
	lease := newTestLease()
	lease.Contract.RevisionBudget = 2
	rt := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{results: []gate.RunResult{{Accepted: false}}}, source)
	store := newMockCheckpointStore()
	rt.SetCheckpointStore(store)
	if err := store.SaveCheckpoint(context.Background(), BuildGateCheckpoint(GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, WorkspacePath: prov.root})); err != nil {
		t.Fatal(err)
	}
	err := rt.Run(context.Background())
	var terminal *TerminalReportError
	if !errors.As(err, &terminal) || !errors.Is(err, ErrLeaseLost) || len(source.calls) != 1 || source.calls[0] != "fail" || store.deleteCount != 0 || prov.cleaned || store.get(lease.TaskID) == nil {
		t.Fatalf("progress terminal loss destroyed recovery or retried: err=%v reports=%v deletes=%d cleanup=%v", err, source.calls, store.deleteCount, prov.cleaned)
	}
}

func TestRuntimeCredentialFailureAfterLossDoesNotReport(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	var loss error
	ctx := WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error { return loss }})
	source := &reportTestSource{}
	prov := &reportTestProvisioner{root: t.TempDir()}
	secret := "test-secret-credential-value"
	if err := os.WriteFile(filepath.Join(prov.root, "output.txt"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{}, source)
	rt.SetSecurityPolicy(&SecurityPolicy{Credentials: map[string]string{"TOKEN": secret}})
	store := newMockCheckpointStore()
	rt.SetCheckpointStore(lossOnCheckpointSave{store, func() { loss = lost }})
	err := rt.Run(ctx)
	if !errors.Is(err, ErrLeaseLost) || len(source.calls) != 0 || store.deleteCount != 0 || prov.cleaned {
		t.Fatalf("credential path reported after loss: err=%v reports=%v deletes=%d cleanup=%v", err, source.calls, store.deleteCount, prov.cleaned)
	}
}

func TestSharedTimeoutCapturedLossDoesNotWrite(t *testing.T) {
	source := &reportTestSource{}
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	err := ReportExecutionTimeout(WithLeaseLossGuard(context.Background(), capturedLossGuard{lost}), source, "token", time.Second)
	if !errors.Is(err, ErrLeaseLost) || len(source.calls) != 0 {
		t.Fatalf("captured loss admitted timeout write: err=%v calls=%v", err, source.calls)
	}
}

func TestRuntimeTransientRetryCancellationPreservesRecovery(t *testing.T) {
	for _, loss := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary_cancel", true: "lease_loss"}[loss], func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			source := &reportTestSource{}
			prov := &reportTestProvisioner{root: t.TempDir()}
			calls := 0
			engine := lossAuditEngine{run: func(context.Context) (gate.StageOutput, error) {
				calls++
				return gate.StageOutput{}, errors.New("529 overloaded")
			}}
			rt := NewRunnerRuntime(newTestLease(), prov, engine, &stubGateRunner{}, source)
			store := newMockCheckpointStore()
			rt.SetCheckpointStore(store)
			if err := store.SaveCheckpoint(ctx, BuildGateCheckpoint(GateCheckpointParams{TaskID: rt.lease.TaskID, LeaseToken: rt.lease.LeaseToken, WorkspacePath: prov.root})); err != nil {
				t.Fatal(err)
			}
			rt.retryWaitFunc = func(context.Context, time.Duration) error {
				if loss {
					cancel(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}})
				} else {
					cancel(context.Canceled)
				}
				return ctx.Err()
			}
			err := rt.Run(ctx)
			want := error(context.Canceled)
			if loss {
				want = ErrLeaseLost
			}
			if !errors.Is(err, want) || calls != 1 || prov.cleaned || store.deleteCount != 0 || store.get(rt.lease.TaskID) == nil || len(source.calls) != 0 || source.records != 0 {
				t.Fatalf("retry cancellation changed recovery contract: err=%v engines=%d cleanup=%v deletes=%d reports=%v audits=%d", err, calls, prov.cleaned, store.deleteCount, source.calls, source.records)
			}
		})
	}
}

func TestRuntimeTimeoutReportingLossPreservesRecovery(t *testing.T) {
	lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
	checks := 0
	ctx := WithLeaseLossGuard(context.Background(), lossAuditGuard{check: func() error {
		checks++
		if checks == 2 {
			return lost
		}
		return nil
	}})
	source := &reportTestSource{}
	prov := &reportTestProvisioner{root: t.TempDir()}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{}, &stubGateRunner{}, source)
	rt.workspace = &Workspace{RootDir: prov.root}
	store := newMockCheckpointStore()
	rt.SetCheckpointStore(store)
	if err := store.SaveCheckpoint(context.Background(), BuildGateCheckpoint(GateCheckpointParams{TaskID: rt.lease.TaskID, LeaseToken: rt.lease.LeaseToken})); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	err := rt.handleExecutionTimeout(ctx)
	if !errors.Is(err, ErrLeaseLost) || store.deleteCount != 0 || prov.cleaned || store.get(rt.lease.TaskID) == nil || len(source.calls) != 0 || logs.Len() != 0 {
		t.Fatalf("timeout reporting loss continued cleanup: err=%v deletes=%d cleanup=%v reports=%v logs=%s", err, store.deleteCount, prov.cleaned, source.calls, logs.String())
	}
}
