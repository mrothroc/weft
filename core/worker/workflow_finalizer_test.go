package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func workflowFinalizerCase(t *testing.T, path string) (*workflowContractFixture, string) {
	t.Helper()
	f := newWorkflowContractFixture(t)
	kind := "escalate"
	switch path {
	case "complete", "initial", "pass":
		kind = "complete"
		if path == "initial" {
			f.lease.Workflow.StartState = "checked"
			f.lease.Workflow.ProcessYAML = strings.SplitN(f.lease.Workflow.ProcessYAML, "gate_bindings:", 2)[0]
		}
		if path == "pass" {
			kind = "escalate"
			f.lease.Workflow.ProcessYAML += "   on_unavailable: pass\n"
			f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
				return nil, workflowContractUnavailable()
			}
		}
	case "declared":
		kind = "fail"
		f.lease.Workflow.ProcessYAML = workflowContractFailureProcess()
	case "timeout":
		kind = "fail"
		f.lease.Contract.ExecutionTimeout = time.Millisecond
		f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
			<-ctx.Done()
			return gate.StageOutput{}, ctx.Err()
		}
	case "partial":
		kind = "fail"
		f.prov.partial, f.prov.err = true, errors.New("partial allocation")
	case "progress":
		kind = "fail"
		f.backend.progressErr = &executor.ProgressReportError{Outcome: executor.ProgressReportRefused, Err: errors.New("progress refused")}
	case "budget", "human", "mixed", "weak":
		f.lease.Contract.RevisionBudget = 2
		if path == "budget" {
			f.lease.Contract.RevisionBudget = 0
		}
		f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
			r := workflowContractReject(names[0])
			if path == "human" || path == "mixed" {
				r.Annotations = []any{"HUMAN_DECISION"}
			}
			if path == "mixed" {
				r.Violations = append(r.Violations, gate.Violation{Description: "automatic finding"})
				r.Annotations = append(r.Annotations, "AUTO_FIX")
			}
			return r, nil
		}
	case "handler":
		f.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, escalation_handler: pause}\n - {name: finished, terminal: true, terminal_kind: success}", 1)
	case "unavailable":
		f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
			return nil, workflowContractUnavailable()
		}
	default:
		t.Fatalf("unknown outcome path %s", path)
	}
	return f, kind
}

type workflowFinalizerDeniedAdmission struct{ cause error }

func (a workflowFinalizerDeniedAdmission) Prepare(context.Context, executor.PreparedOutcome, time.Time) (executor.TerminalDelivery, error) {
	return nil, a.cause
}

func TestWorkflowRunnerFinalizerOutcomeMatrix(t *testing.T) {
	for _, path := range []string{"complete", "initial", "declared", "timeout", "partial", "progress", "human", "mixed", "weak", "budget", "handler", "unavailable", "pass"} {
		for _, arm := range []string{"accepted", "refused", "unknown", "denied"} {
			t.Run(path+"/"+arm, func(t *testing.T) {
				f, kind := workflowFinalizerCase(t, path)
				runner := f.runner(true, nil)
				if path == "weak" {
					runner.SetOmegaQuerier(runWorkStageOmegaQuerier{omega: 1, stable: true})
				}
				cause := errors.New("delivery acknowledgment lost")
				if arm == "refused" || arm == "unknown" {
					f.backend.reportErr[kind] = cause
					f.backend.commitBeforeError = arm == "unknown"
				}
				finalizer := runner.newFinalizer(context.Background(), f.lease)
				if arm == "denied" {
					finalizer = executor.NewRunFinalizer(context.Background(), executor.RunFinalizerConfig{Lease: *f.lease, Source: f.backend, Admission: workflowFinalizerDeniedAdmission{cause}, Provisioner: f.provider(true), Checkpoints: f.store})
				}
				_, err := runner.runWithFinalizer(context.Background(), f.lease, finalizer)
				if arm == "denied" {
					f.trace.wantReports(t)
					if err == nil || !errors.Is(err, cause) || finalizer.Receipt().Confirmed {
						t.Fatalf("denied readiness advanced: %v", err)
					}
					f.evidence(t, true, true)
					return
				}
				if !slices.Equal(f.trace.reports(), []string{kind}) {
					t.Fatalf("terminal reports=%v want exactly one %s", f.trace.reports(), kind)
				}
				if !slices.Equal(f.backend.tokens, []string{f.lease.LeaseToken}) {
					t.Fatalf("report tokens=%v", f.backend.tokens)
				}
				if arm == "refused" || arm == "unknown" {
					assertTerminalError(t, err, kind, cause)
					f.evidence(t, true, true)
					commits := 0
					if arm == "unknown" {
						commits = 1
					}
					if len(f.backend.committed) != commits || finalizer.Receipt().Confirmed || slices.Contains(f.trace.snapshot(), "cleanup") {
						t.Fatal("unknown/refused report destroyed recovery or changed commit trace")
					}
				} else {
					if kind == "complete" {
						if err != nil {
							t.Fatal(err)
						}
					} else if path == "timeout" {
						if !errors.Is(err, executor.ErrExecutionTimeout) {
							t.Fatal(err)
						}
					} else {
						assertHandled(t, err)
					}
					f.evidence(t, kind == "escalate", false)
					if kind == "escalate" && (f.engine.calls != 1 || f.gates.calls != 1 || len(f.backend.records) != 1) {
						t.Fatal("ordinary work after escalation")
					}
				}
				if bound := f.backend.bounds[kind]; bound <= 0 || bound > executor.TerminalDrainBudget {
					t.Fatalf("terminal report has no bounded deadline: %v", bound)
				}
			})
		}
	}
}

func TestWorkflowFinalizerSharedReceipt(t *testing.T) {
	f := newWorkflowContractFixture(t)
	cause := errors.New("engine failure for caller")
	f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) { return gate.StageOutput{}, cause }
	loop := f.loop(true, nil)
	lease, handle, captureErr := loop.captureExecution(context.Background(), f.lease, nil)
	if captureErr != nil {
		t.Fatal(captureErr)
	}
	defer loop.retireExecution(handle)
	runner := f.runner(true, guardTaskSource(f.backend, handle))
	finalizer := runner.newFinalizer(handle.Context(), lease)
	if finalizer.TerminalOutcomeLatch() != handle.TerminalOutcomeLatch() {
		t.Fatal("workflow acquired a second latch")
	}
	_, err := runner.runWithFinalizer(handle.Context(), lease, finalizer)
	if !errors.Is(err, cause) {
		t.Fatal(err)
	}
	f.trace.wantReports(t)
	f.evidence(t, true, true)
	request := executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: "WORKFLOW_FAILED: engine failure for caller"}, AcceptedResult: &executor.HandledRunError{Reason: "WORKFLOW_FAILED"}}
	for range 2 {
		assertHandled(t, finalizer.Finalize(handle.Context(), request))
	}
	f.trace.wantReports(t, "fail")
	f.evidence(t, false, false)
	if receipt := finalizer.Receipt(); !receipt.Attempted || !receipt.Confirmed || receipt.Kind != executor.TerminalReportFail {
		t.Fatalf("shared receipt=%+v", receipt)
	}
}

func TestWorkflowFinalizerEscalationDehydration(t *testing.T) {
	for _, path := range []string{"human", "handler"} {
		t.Run(path, func(t *testing.T) {
			f, _ := workflowFinalizerCase(t, path)
			payload := &executor.DehydrationPayload{WorkspacePatch: []byte("distinct patch"), PatchFormat: "git-diff-unified", ProcessState: "review", Model: "model", RevisionCount: 3, GateHistory: []executor.GateAttempt{{AttemptNumber: 2}}, ImageDigest: "sha256:distinct", EngineMetadata: map[string]string{"engine": "distinct"}}
			loop := f.loop(true, nil)
			lease, handle, captureErr := loop.captureExecution(context.Background(), f.lease, nil)
			if captureErr != nil {
				t.Fatal(captureErr)
			}
			defer loop.retireExecution(handle)
			runner := f.runner(true, guardTaskSource(f.backend, handle))
			dehydrator := &mockDehydrator{payload: payload}
			runner.SetDehydrator(dehydrator)
			raw, marshalErr := json.Marshal(payload)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			var expected executor.DehydrationPayload
			if unmarshalErr := json.Unmarshal(raw, &expected); unmarshalErr != nil {
				t.Fatal(unmarshalErr)
			}
			admission := workflowMutationAdmission{LeaseHandle: handle, mutate: func() {
				payload.WorkspacePatch[0] = 'X'
				payload.GateHistory[0].AttemptNumber = 9
				payload.EngineMetadata["engine"] = "changed"
			}}
			finalizer := executor.NewRunFinalizer(handle.Context(), executor.RunFinalizerConfig{Lease: *lease, Source: runner.reporter, Admission: admission, Provisioner: runner.provisioner, Checkpoints: runner.checkpointStore})
			_, err := runner.runWithFinalizer(handle.Context(), lease, finalizer)
			assertHandled(t, err)
			f.trace.wantReports(t, "escalate")
			if len(f.backend.events) != 1 || !dehydrator.called || !reflect.DeepEqual(f.backend.events[0].Dehydration, &expected) {
				t.Fatalf("single escalation lost dehydration payload: %+v", f.backend.events)
			}
			if f.backend.events[0].Metadata["worktree_path"] != f.prov.root {
				t.Fatal("escalation lost retained worktree path")
			}
			f.trace.before(t, "disposition:recovery-unsettled", "escalate")
			f.trace.before(t, "escalate", "delete")
			f.trace.before(t, "delete", "disposition:inspection-only")
			f.evidence(t, true, false)
		})
	}
}

func TestWorkflowFinalizerRetention(t *testing.T) {
	for _, path := range []string{"human", "mixed", "budget", "unavailable", "handler"} {
		t.Run(path, func(t *testing.T) {
			f, _ := workflowFinalizerCase(t, path)
			assertHandled(t, f.loop(true, nil).runTask(context.Background(), f.lease))
			f.trace.wantReports(t, "escalate")
			f.evidence(t, true, false)
			if slices.Contains(f.trace.snapshot(), "cleanup") {
				t.Fatal("inspection escalation invoked cleanup")
			}
		})
	}
}

type workflowScopeSource struct {
	*workflowContractBackend
	check func(context.Context)
}

func (s *workflowScopeSource) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	s.check(ctx)
	return s.workflowContractBackend.Escalate(ctx, token, event)
}
func TestWorkflowFinalizerCallerScope(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			f, _ := workflowFinalizerCase(t, "human")
			binding := executor.LeaseBinding{ExecutionID: f.lease.ExecutionID, TaskID: f.lease.TaskID, Lease: executor.LeaseRef{Token: f.lease.LeaseToken, Generation: f.lease.LeaseGeneration}}
			type scopeKey struct{}
			ctx := context.WithValue(context.Background(), scopeKey{}, "caller")
			if bound {
				ctx = executor.WithLeaseBinding(ctx, binding)
			}
			observed := false
			source := &workflowScopeSource{workflowContractBackend: f.backend, check: func(ctx context.Context) {
				observed = true
				got, ok := executor.LeaseBindingFromContext(ctx)
				if ok != bound || ok && !got.Equal(binding) || ctx.Value(scopeKey{}) != "caller" {
					t.Error("changed caller context scope")
				}
			}}
			runner := f.runner(true, source)
			assertHandled(t, runner.RunWorkflow(ctx, f.lease))
			if !observed {
				t.Fatal("scope observer not reached")
			}
		})
	}
}

type workflowMutationAdmission struct {
	*LeaseHandle
	mutate func()
}

func (a workflowMutationAdmission) Prepare(ctx context.Context, out executor.PreparedOutcome, deadline time.Time) (executor.TerminalDelivery, error) {
	a.mutate()
	return a.LeaseHandle.Prepare(ctx, out, deadline)
}

func TestWorkflowFinalizerUnavailableReason(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			f, _ := workflowFinalizerCase(t, "unavailable")
			want := "workflow escalated"
			if auto {
				f.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "executor_action: execute", "executor_action: ''", 1) + "   auto: true\n"
				want = "gate unavailable"
			}
			err := f.runner(true, nil).RunWorkflow(context.Background(), f.lease)
			var handled *executor.HandledRunError
			if !errors.As(err, &handled) || handled.Reason != want {
				t.Fatalf("changed unavailable handled reason: %v want=%s", err, want)
			}
			f.trace.wantReports(t, "escalate")
			if len(f.backend.events) != 1 || f.backend.events[0].Reason != "GATE_UNAVAILABLE" {
				t.Fatal("changed unavailable report reason")
			}
		})
	}
}
