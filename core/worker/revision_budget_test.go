package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestRevisionBudgetBothRunners(t *testing.T) {
	t.Run("acquisition", func(t *testing.T) { runRevisionBudgetCases(t, false) })
	t.Run("resume_new_acquisition", func(t *testing.T) { runRevisionBudgetCases(t, true) })
}

func TestWorkflowAutoGateRevisionBudget(t *testing.T) {
	for _, budget := range []int{-1, 0, 1, 2} {
		for _, target := range []string{"gated", "ungated"} {
			t.Run(fmt.Sprintf("always_reject/%s/%d", target, budget), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				f.lease.Contract.RevisionBudget = budget
				f.lease.Workflow.ProcessYAML = workflowContractAutoRewind
				if target == "gated" {
					f.lease.Workflow.StartState = "revising"
				} else {
					f.lease.Workflow.ProcessYAML = strings.Replace(workflowContractAutoRewind, " - transition: {from: revising, to: inspect}\n   gate: revision-check\n", "", 1)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
					if f.engine.calls > 1+max(0, budget) {
						cancel()
						return gate.StageOutput{}, errors.New("auto rerun budget exceeded")
					}
					return gate.StageOutput{Data: "distinct output"}, nil
				}
				auto := 0
				f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
					if names[0] == "revision-check" {
						return approveResult(names[0]), nil
					}
					auto++
					result := workflowContractReject(names[0])
					result.Violations[0].Description = fmt.Sprintf("auto finding %d", auto)
					return result, nil
				}
				assertHandled(t, f.runner(false, nil).RunWorkflow(ctx, f.lease))
				f.trace.wantReports(t, "escalate")
				event := f.backend.events[0]
				if f.engine.calls != 1+max(0, budget) || auto != f.engine.calls || event.RevisionCount != max(0, budget) || event.RevisionBudget != budget || event.Reason != executor.EscalationReasonBudgetExhausted {
					t.Fatalf("auto rerun budget exceeded: engines=%d auto=%d event=%+v", f.engine.calls, auto, event)
				}
				for i, spec := range f.engine.specs[1:] {
					if !strings.Contains(string(spec), fmt.Sprintf("auto finding %d", i+1)) {
						t.Fatalf("auto rejection findings missing: spec=%s", spec)
					}
					if !strings.Contains(string(spec), "remote_check") {
						t.Fatalf("feedback lost gate identity: %s", spec)
					}
				}
				f.evidence(t, true, false)
			})
		}
	}
	for _, text := range []bool{false, true} {
		t.Run(fmt.Sprintf("feedback/augmented_text=%v", text), func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Workflow.ProcessYAML = workflowContractAutoRewind
			f.lease.Contract.RevisionBudget = 1
			if text {
				f.lease.TaskSpec = []byte("opaque execution instruction")
			}
			calls := 0
			f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
				if names[0] == "revision-check" {
					return approveResult(names[0]), nil
				}
				calls++
				if calls == 1 {
					return workflowContractReject(names[0]), nil
				}
				return approveResult(names[0]), nil
			}
			if err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease); err != nil {
				t.Fatal(err)
			}
			f.trace.wantReports(t, "complete")
			if f.engine.calls != 2 || !strings.Contains(string(f.engine.specs[1]), "rejection feedback") {
				t.Fatal("auto rejection findings missing")
			}
			result := f.backend.results[0]
			if result.RevisionCount != 1 || *result.Completion.Revisions != 1 {
				t.Fatal("revision projections disagree")
			}
		})
	}
}

const revisionMixedProcess = `process: {name: mixed-revisions}
initial: first
states:
 - {name: first, executor_action: execute}
 - {name: reviewed}
 - {name: bridge}
 - {name: audited}
 - {name: second, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [reviewed, bridge]}
 - {from: reviewed, to: [bridge]}
 - {from: bridge, to: [audited]}
 - {from: audited, to: [second]}
 - {from: second, to: [done]}
gate_bindings:
 - transition: {from: first, to: reviewed}
   gate: work-check
 - transition: {from: bridge, to: audited}
   gate: remote_check
   auto: true
 - transition: {from: second, to: done}
   gate: second-check
`

func TestWorkflowRevisionBudgetMultiStage(t *testing.T) {
	for _, path := range []string{"work_then_work", "work_then_auto", "auto_then_work", "rewind_then_forward"} {
		t.Run(path, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Workflow.ProcessYAML = revisionMixedProcess
			f.lease.Contract.RevisionBudget = 1
			calls := map[string]int{}
			f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
				name := names[0]
				calls[name]++
				reject := (name == "work-check" && calls[name] == 1 && (path == "work_then_work" || path == "work_then_auto")) ||
					(name == "remote_check" && calls[name] == 1 && path != "work_then_work") ||
					(name == "second-check" && calls[name] == 1 && (path == "work_then_work" || path == "auto_then_work"))
				if reject {
					return workflowContractReject(name), nil
				}
				return approveResult(name), nil
			}
			err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease)
			if path == "rewind_then_forward" {
				if err != nil {
					t.Fatal(err)
				}
				f.trace.wantReports(t, "complete")
				result := f.backend.results[0]
				if f.engine.calls != 3 || result.RevisionCount != 1 || *result.Completion.Revisions != 1 {
					t.Fatal("forward stage consumed revision credit")
				}
			} else {
				assertHandled(t, err)
				f.trace.wantReports(t, "escalate")
				wantEngines := 3
				if path == "work_then_auto" {
					wantEngines = 2
				}
				if f.engine.calls != wantEngines || f.backend.events[0].RevisionCount != 1 || f.backend.events[0].Reason != executor.EscalationReasonBudgetExhausted {
					t.Fatal("lease-wide budget exceeded")
				}
				f.evidence(t, true, false)
			}
			if !strings.Contains(string(f.engine.specs[1]), "rejection feedback") {
				t.Fatal("rejection findings missing")
			}
		})
	}
}

func TestRevisionBudgetResumeBoundary(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		for _, reject := range []bool{false, true} {
			t.Run(fmt.Sprintf("workflow=%v/reject=%v", workflow, reject), func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				f.lease.ExecutionID = "budget-resume-execution"
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				store := &rrCaptureStore{resumeMockCheckpointStore: newResumeMockCheckpointStore(), onSave: func(executor.GateCheckpoint) { cancel() }}
				f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) { return nil, context.DeadlineExceeded }
				var err error
				if workflow {
					run := f.runner(false, nil)
					run.SetCheckpointStore(store)
					run.SetRetryWaitFunc(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
					err = run.RunWorkflow(ctx, f.lease)
				} else {
					run := executor.NewRunnerRuntime(*f.lease, f.prov, f.engine, f.gates, f.backend)
					run.SetCheckpointStore(store)
					err = run.Run(ctx)
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("producer did not stop with its gate checkpoint: %v", err)
				}
				cp := store.snapshot()
				if cp == nil {
					t.Fatal("producer saved no checkpoint")
				}
				cp.RetryCount = 99
				f.store.checkpoints[f.lease.TaskID] = cp
				expiry := cp.ExpiresAt
				f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
					if reject {
						return workflowContractReject(names[0]), nil
					}
					return approveResult(names[0]), nil
				}
				err = f.loop(false, nil).processCheckpoint(context.Background(), cp)
				if f.engine.calls != 1 {
					t.Fatal("gate-only resume executed engine")
				}
				if reject {
					assertHandled(t, err)
					f.trace.wantReports(t, "escalate")
					if f.backend.events[0].Reason != "GATE_REJECTED_ON_RESUME" {
						t.Fatalf("resume reason changed: %+v", f.backend.events)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					f.trace.wantReports(t, "complete")
					result := f.backend.results[0]
					if result.Completion == nil || result.Completion.Scope != executor.CompletionScopeCheckpointResume || result.Completion.Revisions != nil {
						t.Fatal("unknown resume revisions fabricated")
					}
				}
				if len(f.backend.tokens) != 1 || f.backend.tokens[0] != cp.LeaseToken || cp.RetryCount != 99 || !cp.ExpiresAt.Equal(expiry) {
					t.Fatal("saved acquisition or retry metadata changed")
				}
			})
		}
	}
}

func TestWorkflowRevisionMetricsIndependentOfStages(t *testing.T) {
	t.Run("forward_stages", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		f.lease.Workflow.ProcessYAML = workflowContractTwoStages
		f.lease.Contract.RevisionBudget = 0
		if err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease); err != nil {
			t.Fatal(err)
		}
		result := f.backend.results[0]
		if f.engine.calls != 2 || result.RevisionCount != 0 || *result.Completion.Revisions != 0 || *result.Completion.GateEvaluations != 2 {
			t.Fatal("stage number leaked into revisions")
		}
		for _, record := range f.backend.records {
			if record.Attempt != 1 {
				t.Fatal("revision usage leaked into evaluation attempts")
			}
		}
	})
	t.Run("state_escalation", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		f.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, escalation_handler: pause}\n - {name: finished, terminal: true, terminal_kind: success}", 1)
		run := f.runner(false, nil)
		run.SetDehydrator(&mockDehydrator{})
		assertHandled(t, run.RunWorkflow(context.Background(), f.lease))
		event := f.backend.events[0]
		if event.RevisionCount != 0 || event.Dehydration == nil || event.Dehydration.RevisionCount != 0 {
			t.Fatal("stage number leaked into revisions")
		}
	})
}

type revisionDeniedEntryBackend struct {
	*workflowContractBackend
}

func (b revisionDeniedEntryBackend) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	if from == "review" && to == "working" {
		return errors.New("revision re-entry denied")
	}
	return b.workflowContractBackend.EnterWorkflowState(ctx, token, from, to)
}

func TestRevisionAdmissionAfterReadiness(t *testing.T) {
	for _, path := range []string{"denied", "engine_failure"} {
		t.Run(path, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Contract.RevisionBudget = 1
			f.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, " - {name: checked,", " - {name: review}\n - {name: checked,", 1)
			f.lease.Workflow.ProcessYAML = strings.Replace(f.lease.Workflow.ProcessYAML, "- {from: working, to: [checked]}", "- {from: working, to: [review]}\n - {from: review, to: [checked]}", 1)
			f.lease.Workflow.ProcessYAML = strings.Replace(f.lease.Workflow.ProcessYAML, "from: working, to: checked", "from: review, to: checked", 1)
			f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
				return workflowContractReject(names[0]), nil
			}
			run := f.runner(false, nil)
			if path == "denied" {
				run.reporter = revisionDeniedEntryBackend{f.backend}
			} else {
				f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
					if f.engine.calls == 2 {
						return gate.StageOutput{}, errors.New("engine failed after admission")
					}
					return gate.StageOutput{Data: "output"}, nil
				}
			}
			// Expose the invocation's owner to check the exact admission boundary.
			run.revisionBudget = executor.NewRevisionBudget(1)
			run.completion = &workflowCompletion{budget: run.revisionBudget}
			run.finalizer = run.newFinalizer(context.Background(), f.lease)
			run.workspaceRecovery = run.finalizer.WorkspaceRecoveryState()
			ctx := run.finalizer.Context(context.Background())
			err := run.finalizer.FinishRun(ctx, run.runWorkflow(ctx, f.lease))
			if err == nil {
				t.Fatal("denied/failed execution completed")
			}
			wantUsed, wantEngines := 0, 1
			if path == "engine_failure" {
				wantUsed, wantEngines = 1, 2
			}
			if run.revisionBudget.Used() != wantUsed || f.engine.calls != wantEngines {
				t.Fatal("unadmitted rerun consumed revision credit")
			}
		})
	}
}

func TestBudgetPromptBothRunners(t *testing.T) {
	for _, mode := range []string{"workflow", "flat", "automatic"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			if mode == "automatic" {
				f.lease.Workflow.ProcessYAML = workflowContractAutoRewind
			}
			f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
				if names[0] == "revision-check" {
					return approveResult(names[0]), nil
				}
				return workflowContractReject(names[0]), nil
			}
			ctx := executor.WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
			if mode == "flat" {
				assertHandled(t, executor.NewRunnerRuntime(*f.lease, f.prov, f.engine, f.gates, f.backend).Run(ctx))
			} else {
				assertHandled(t, f.runner(false, nil).RunWorkflow(ctx, f.lease))
			}
			f.trace.wantReports(t, "escalate")
			e := f.backend.events[0]
			if !strings.Contains(e.Question, "rejection feedback") || !strings.Contains(e.Question, "Reruns 0/0.") || !strings.HasPrefix(e.Question, "Revision budget exhausted at "+e.Metadata["gate_name"]+".") || len(e.Options) != 1 || e.Options[0] != "Reassess the remaining work" {
				t.Fatalf("budget question=%q choices=%q", e.Question, e.Options)
			}
		})
	}
}
