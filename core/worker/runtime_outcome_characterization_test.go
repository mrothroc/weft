package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type outcomeBaselineBackend struct {
	*workflowContractBackend
	ackErr error
}

func (b *outcomeBaselineBackend) AckTask(ctx context.Context, token string) error {
	if err := b.workflowContractBackend.AckTask(ctx, token); err != nil {
		return err
	}
	return b.ackErr
}

// The callback runs after the real guarded source has acknowledged the report,
// not inside its provider call. The known fixture's audit/state capabilities
// remain present; its absent output capability remains absent.
type outcomeBaselineAcknowledgedSource struct {
	executor.TaskSource
	executor.GateEvaluationRecorder
	executor.WorkflowStateReporter
	after func(string)
}

func (s *outcomeBaselineAcknowledgedSource) Complete(ctx context.Context, token string, result executor.RunResult) error {
	err := s.TaskSource.Complete(ctx, token, result)
	if err == nil {
		s.after("complete")
	}
	return err
}

func (s *outcomeBaselineAcknowledgedSource) Fail(ctx context.Context, token, reason string) error {
	err := s.TaskSource.Fail(ctx, token, reason)
	if err == nil {
		s.after("fail")
	}
	return err
}

func (s *outcomeBaselineAcknowledgedSource) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	err := s.TaskSource.Escalate(ctx, token, event)
	if err == nil {
		s.after("escalate")
	}
	return err
}

type outcomeBaselineHumanClassifier struct{ fakeActionClassProvider }

func (outcomeBaselineHumanClassifier) ShouldEscalate([]gate.Violation, []any) bool {
	return true
}

func TestRunnerRuntimeConfirmedOutcomeLossSources(t *testing.T) {
	paths := []string{"complete", "timeout", "ack", "provision", "partial_provision", "engine", "credential", "gate_fail", "progress_refused", "progress_unavailable", "human", "budget", "unavailable"}
	for _, path := range paths {
		for _, source := range []string{"parent_cancel", "heartbeat_refusal", "heartbeat_snapshot", "cleanup"} {
			for _, early := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/before_confirmation=%v", path, source, early), func(t *testing.T) {
					f := newWorkflowContractFixture(t)
					f.lease.Workflow = nil
					f.lease.ExecutionID = "outcome-baseline-run"
					f.lease.Contract.RevisionBudget = 0
					parent, cancel := context.WithCancel(context.Background())
					defer cancel()
					var released, published atomic.Int32
					h := newLeaseHandle(parent, executor.LeaseBinding{ExecutionID: f.lease.ExecutionID, TaskID: f.lease.TaskID, Lease: executor.LeaseRef{Token: f.lease.LeaseToken, Generation: f.lease.LeaseGeneration}}, func() { released.Add(1) }, func(executor.LeaseLoss) { published.Add(1) })
					defer h.Retire()
					ctx := executor.WithLeaseLossGuard(h.Context(), h)
					w := f.loop(false, nil)
					w.runs.handles[h.Binding().ExecutionID] = h
					// Capture the real snapshot before acknowledgment, then deliver
					// its loss against that same acquisition after acknowledgment.
					snapshot := w.snapshotHandles()
					if len(snapshot) != 1 || snapshot[0] != h {
						t.Fatal("heartbeat snapshot did not capture this acquisition")
					}
					injected := 0
					inject := func() {
						injected++
						cause := errors.New("injected ownership loss")
						switch source {
						case "parent_cancel":
							cancel()
							_ = h.LossError()
						case "heartbeat_refusal":
							w.refuseHeartbeat(cause)
						case "heartbeat_snapshot":
							for _, captured := range snapshot {
								captured.Lose(executor.LeaseLossHeartbeatRefused, cause)
							}
						case "cleanup":
							h.Lose(executor.LeaseLossOwnerMismatch, cause)
						}
						if errors.Is(h.LossError(), executor.ErrLeaseLost) {
							select {
							case <-h.observed:
							case <-time.After(2 * time.Second):
								t.Fatal("winning loss did not finish observation")
							}
						}
					}
					backend := &outcomeBaselineBackend{workflowContractBackend: f.backend}
					wantReports := []string{"fail"}
					wantEngine, wantGates := 1, 1
					wantReason := ""
					switch path {
					case "complete":
						wantReports = []string{"complete"}
					case "timeout":
						wantReports, wantGates = []string{"fail"}, 0
						f.lease.Contract.ExecutionTimeout = time.Millisecond
						f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
							<-ctx.Done()
							return gate.StageOutput{}, ctx.Err()
						}
					case "ack":
						backend.ackErr = errors.New("ack failed")
						wantEngine, wantGates, wantReason = 0, 0, "ACK_FAILED"
					case "provision", "partial_provision":
						f.prov.err = errors.New("provision failed")
						f.prov.partial = path == "partial_provision"
						wantEngine, wantGates, wantReason = 0, 0, "WORKSPACE_FAILURE"
					case "engine":
						f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
							return gate.StageOutput{}, errors.New("engine failed")
						}
						wantGates, wantReason = 0, "ENGINE_CRASH"
					case "credential":
						wantReports, wantReason = []string{"fail"}, "CREDENTIAL_LEAK"
						f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
							err := os.WriteFile(filepath.Join(f.prov.root, "credential.txt"), []byte("outcome-baseline-secret"), 0600)
							return gate.StageOutput{Data: "output"}, err
						}
					case "gate_fail":
						wantReports, wantReason = []string{"fail"}, "GATE_ERROR: INVALID_PARAMS: script_path is required"
						f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
							return nil, malformedAuditError()
						}
					case "progress_refused", "progress_unavailable":
						wantReports = []string{"fail"}
						f.lease.Contract.RevisionBudget = 2
						outcome := executor.ProgressReportRefused
						wantReason = "PROGRESS_REPORT_REFUSED: progress 33% (revision 1/2 after gate rejection): progress report refused: progress rejected"
						if path == "progress_unavailable" {
							outcome, wantReason = executor.ProgressReportUnavailable, "PROGRESS_REPORT_UNAVAILABLE: progress 33% (revision 1/2 after gate rejection): progress report unavailable: progress rejected"
						}
						f.backend.progressErr = &executor.ProgressReportError{Outcome: outcome, Err: errors.New("progress rejected")}
						f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
							return workflowContractReject(names[0]), nil
						}
					case "human", "budget":
						wantReports = []string{"escalate"}
						wantReason = "BUDGET_EXHAUSTED"
						if path == "human" {
							wantReports, wantReason = []string{"escalate"}, "HUMAN_REVIEW_REQUESTED"
						}
						f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
							return workflowContractReject(names[0]), nil
						}
					case "unavailable":
						wantReports, wantReason = []string{"escalate"}, "GATE_UNAVAILABLE"
						f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
							return nil, workflowContractUnavailable()
						}
					}
					guarded := guardTaskSource(backend, h)
					actualCleanup := source == "cleanup" && path != "ack" && path != "provision" && path != "human" && path != "budget" && path != "unavailable"
					if actualCleanup && !early {
						f.prov.afterCleanup = inject
					}
					acknowledged := 0
					src := &outcomeBaselineAcknowledgedSource{TaskSource: guarded, GateEvaluationRecorder: guarded.(executor.GateEvaluationRecorder), WorkflowStateReporter: guarded.(executor.WorkflowStateReporter)}
					src.after = func(string) {
						acknowledged++
						if !early && !actualCleanup && acknowledged == len(wantReports) {
							inject()
						}
					}
					rt := executor.NewRunnerRuntime(*f.lease, guardProvisioner(f.prov, h), guardEngine(f.engine, h), guardedGates{runner: f.gates, handle: h}, src)
					rt.SetCheckpointStore(guardedCheckpoints{store: f.store, handle: h})
					rt.SetTerminalAdmission(h)
					if path == "human" {
						rt.SetEscalationClassifier(outcomeBaselineHumanClassifier{})
					}
					if path == "credential" {
						rt.SetSecurityPolicy(&executor.SecurityPolicy{Credentials: map[string]string{"TOKEN": "outcome-baseline-secret"}})
					}
					if early {
						// Existing recovery evidence precedes a loss that prevents any
						// readiness or acknowledgment, including local cancellation.
						if err := os.MkdirAll(f.prov.root, 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(f.prov.root, "evidence"), []byte("prior recovery"), 0600); err != nil {
							t.Fatal(err)
						}
						inject()
					}
					err := rt.Run(ctx)
					if injected != 1 {
						t.Fatalf("loss source reached %d times, want once", injected)
					}
					if early {
						if !errors.Is(err, executor.ErrLeaseLost) || published.Load() != 1 || released.Load() != 1 || acknowledged != 0 || f.engine.calls != 0 || f.gates.calls != 0 {
							t.Fatalf("preconfirmation loss lost authority: err=%v published=%d released=%d acknowledged=%d", err, published.Load(), released.Load(), acknowledged)
						}
						f.trace.wantReports(t)
						f.evidence(t, true, true)
					} else {
						if errors.Is(err, executor.ErrLeaseLost) {
							t.Fatalf("confirmed outcome overwritten by late loss: %v", err)
						}
						switch path {
						case "complete":
							if err != nil {
								t.Fatalf("confirmed completion overwritten by late loss: %v", err)
							}
						case "timeout":
							if !errors.Is(err, executor.ErrExecutionTimeout) {
								t.Fatalf("confirmed timeout changed: %v", err)
							}
						default:
							var handled *executor.HandledRunError
							if !errors.As(err, &handled) || handled.Reason != wantReason {
								t.Fatalf("confirmed handled outcome changed: %v, want %s", err, wantReason)
							}
						}
						f.trace.wantReports(t, wantReports...)
						if !slices.Equal(f.backend.committed, wantReports) || acknowledged != len(wantReports) || published.Load() != 0 || released.Load() != 0 || h.LossError() != nil {
							t.Fatalf("confirmed terminal accepted late ownership loss or repeated report: committed=%v acknowledged=%d published=%d released=%d loss=%v", f.backend.committed, acknowledged, published.Load(), released.Load(), h.LossError())
						}
						if f.engine.calls != wantEngine || f.gates.calls != wantGates {
							t.Fatalf("ordinary work after terminal outcome: engine=%d gate=%d, want %d/%d", f.engine.calls, f.gates.calls, wantEngine, wantGates)
						}
						inspection := path == "human" || path == "budget" || path == "unavailable"
						f.evidence(t, inspection, false)
						cleanups := 0
						for _, operation := range f.trace.snapshot() {
							if operation == "cleanup" {
								cleanups++
							}
						}
						if inspection && cleanups != 0 {
							t.Fatal("inspection escalation invoked cleanup")
						}
						if actualCleanup && cleanups != 1 {
							t.Fatal("loss was not injected during real cleanup")
						}
					}
					h.Retire()
					if released.Load() != 1 {
						t.Fatalf("retirement released permit %d times", released.Load())
					}
				})
			}
		}
	}
}
