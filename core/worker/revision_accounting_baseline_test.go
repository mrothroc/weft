package worker

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// This table pins the two runners' current displays independently of their
// execution limits, so changing either accounting path remains observable.
func TestRevisionAccountingBaselineBothRunners(t *testing.T) { runRevisionBudgetCases(t, false) }

func runRevisionBudgetCases(t *testing.T, resume bool) {
	t.Helper()
	cases := []struct {
		name                                 string
		budget, rejections, executions, used int
		escalate, human                      bool
	}{
		{name: "negative_pass", budget: -1, executions: 1},
		{name: "zero_pass", executions: 1},
		{name: "negative_rejection", budget: -1, rejections: -1, executions: 1, used: 0, escalate: true},
		{name: "zero_rejection", rejections: -1, executions: 1, used: 0, escalate: true},
		{name: "boundary_success", budget: 2, rejections: 2, executions: 3, used: 2},
		{name: "one_exhaustion", budget: 1, rejections: -1, executions: 2, used: 1, escalate: true},
		{name: "exhaustion", budget: 2, rejections: -1, executions: 3, used: 2, escalate: true},
		{name: "human_initial", budget: 2, executions: 1, escalate: true, human: true},
	}
	for _, workflow := range []bool{false, true} {
		runnerName := "runtime"
		if workflow {
			runnerName = "workflow"
		}
		for _, tc := range cases {
			t.Run(runnerName+"/"+tc.name, func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				f.lease.Contract.RevisionBudget = tc.budget
				if resume {
					f.lease.LeaseToken = "new-acquisition"
					f.lease.LeaseGeneration = "2"
					f.lease.Contract.ResumeFrom = "prior-engine-session"
					f.lease.ResumeDecisions = []executor.ResumeDecision{{Question: "prior question", Answer: "resolved answer"}}
				}
				f.gates.fn = func(_ context.Context, names []string, n int) (*gate.RunResult, error) {
					if tc.human || tc.rejections < 0 || n <= tc.rejections {
						result := workflowContractReject(names[0])
						if tc.human {
							result.Annotations = []any{"HUMAN_DECISION"}
						}
						return result, nil
					}
					return approveResult(names[0]), nil
				}
				var err error
				if workflow {
					err = f.runner(false, nil).RunWorkflow(context.Background(), f.lease)
				} else {
					runtime := executor.NewRunnerRuntime(*f.lease, f.prov, f.engine, f.gates, f.backend)
					runtime.SetCheckpointStore(f.store)
					runtime.SetEscalationClassifier(NewFakeActionClassProvider())
					err = runtime.Run(context.Background())
				}
				if f.engine.calls != tc.executions || f.gates.calls != tc.executions || len(f.backend.records) != tc.executions {
					t.Fatalf("execution limit: engines=%d gates=%d audits=%d want=%d", f.engine.calls, f.gates.calls, len(f.backend.records), tc.executions)
				}
				if tc.escalate {
					assertHandled(t, err)
					f.trace.wantReports(t, "escalate")
					if len(f.backend.events) != 1 {
						t.Fatalf("events=%+v", f.backend.events)
					}
					event := f.backend.events[0]
					wantCount := tc.used
					wantReason := executor.EscalationReasonBudgetExhausted
					if tc.human {
						wantReason = executor.EscalationReasonHumanReviewRequest
					}
					if event.RevisionCount != wantCount || event.RevisionBudget != tc.budget || event.Reason != wantReason {
						t.Fatalf("escalation usage: count=%d budget=%d reason=%s want count=%d budget=%d reason=%s", event.RevisionCount, event.RevisionBudget, event.Reason, wantCount, tc.budget, wantReason)
					}
					f.evidence(t, true, false)
				} else {
					if err != nil {
						t.Fatal(err)
					}
					f.trace.wantReports(t, "complete")
					if len(f.backend.results) != 1 {
						t.Fatalf("results=%+v", f.backend.results)
					}
					result := f.backend.results[0]
					wantResult := tc.used
					if result.RevisionCount != wantResult || result.Completion == nil || result.Completion.Revisions == nil || *result.Completion.Revisions != tc.used {
						t.Fatalf("completion usage: result=%+v want result count=%d summary=%d", result, wantResult, tc.used)
					}
					f.evidence(t, false, false)
				}
				if tc.rejections > 0 && !strings.Contains(string(f.engine.specs[1]), "rejection feedback") {
					t.Fatal("work rejection findings missing from admitted rerun")
				}
			})
		}
	}
}

func TestWorkflowRevisionAccountingBaselineMultiStage(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Workflow.ProcessYAML = workflowContractTwoStages
	f.lease.Contract.RevisionBudget = 1
	f.gates.fn = func(_ context.Context, names []string, n int) (*gate.RunResult, error) {
		if n%2 == 1 {
			return workflowContractReject(names[0]), nil
		}
		return approveResult(names[0]), nil
	}
	assertHandled(t, f.runner(false, nil).RunWorkflow(context.Background(), f.lease))
	f.trace.wantReports(t, "escalate")
	if f.engine.calls != 3 || f.gates.calls != 3 || len(f.backend.records) != 3 || len(f.backend.events) != 1 || f.backend.events[0].RevisionCount != 1 {
		t.Fatalf("lease-wide allowance: engines=%d gates=%d audits=%d events=%+v", f.engine.calls, f.gates.calls, len(f.backend.records), f.backend.events)
	}
	if !strings.Contains(string(f.engine.specs[1]), "rejection feedback") {
		t.Fatal("stage rerun omitted findings")
	}
	f.evidence(t, true, false)
}

func TestWorkflowAutoRewindAccountingBaseline(t *testing.T) {
	for _, alwaysReject := range []bool{true, false} {
		t.Run(fmt.Sprintf("always_reject=%v", alwaysReject), func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Workflow.ProcessYAML = workflowContractAutoRewind
			f.lease.Contract.RevisionBudget = 1
			if !alwaysReject {
				f.lease.Contract.RevisionBudget = 2
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const iterationCap = 4
			f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
				if f.engine.calls == iterationCap {
					cancel()
					return gate.StageOutput{}, context.Canceled
				}
				return gate.StageOutput{Data: "output"}, nil
			}
			autoCalls := 0
			f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
				if names[0] == "revision-check" {
					return approveResult(names[0]), nil
				}
				if names[0] != "remote_check" {
					t.Fatalf("unexpected gate route %v", names)
				}
				autoCalls++
				if !alwaysReject && autoCalls == 3 {
					return approveResult(names[0]), nil
				}
				return workflowContractReject(names[0]), nil
			}
			err := f.runner(false, nil).RunWorkflow(ctx, f.lease)
			wantAuto, wantAudits := 2, 3
			if alwaysReject {
				assertHandled(t, err)
				f.trace.wantReports(t, "escalate")
				if f.engine.calls != 2 || len(f.backend.events) != 1 || f.backend.events[0].RevisionCount != 1 {
					t.Fatalf("auto budget: engines=%d events=%+v", f.engine.calls, f.backend.events)
				}
				f.evidence(t, true, false)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				f.trace.wantReports(t, "complete")
				if f.engine.calls != 3 || len(f.backend.results) != 1 {
					t.Fatalf("auto completion: engines=%d results=%+v", f.engine.calls, f.backend.results)
				}
				result := f.backend.results[0]
				if result.RevisionCount != 2 || result.Completion == nil || result.Completion.Revisions == nil || *result.Completion.Revisions != 2 {
					t.Fatalf("auto completion counts: result=%+v", result)
				}
				f.evidence(t, false, false)
				wantAuto, wantAudits = 3, 5
			}
			if autoCalls != wantAuto || f.gates.calls != wantAudits || len(f.backend.records) != wantAudits {
				t.Fatalf("later-auto route: auto=%d gates=%d audits=%d", autoCalls, f.gates.calls, len(f.backend.records))
			}
			for i, spec := range f.engine.specs[1:] {
				if !strings.Contains(string(spec), "rejection feedback") {
					t.Fatalf("auto rerun %d omitted findings", i+1)
				}
			}
		})
	}
}

func TestWorkflowRevisionAccountingBaselineGateRetry(t *testing.T) {
	for _, rejectAfterRetry := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject_after_retry=%v", rejectAfterRetry), func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Contract.RevisionBudget = 0
			if rejectAfterRetry {
				f.lease.Contract.RevisionBudget = 1
			}
			savedRetry := -1
			f.gates.fn = func(_ context.Context, names []string, n int) (*gate.RunResult, error) {
				if n == 1 {
					return nil, context.DeadlineExceeded
				}
				if n == 2 {
					savedRetry = f.store.get(f.lease.TaskID).RetryCount
					if rejectAfterRetry {
						return workflowContractReject(names[0]), nil
					}
				}
				return approveResult(names[0]), nil
			}
			if err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease); err != nil {
				t.Fatal(err)
			}
			f.trace.wantReports(t, "complete")
			wantEngines, wantRevisions := 1, 0
			if rejectAfterRetry {
				wantEngines, wantRevisions = 2, 1
			}
			if f.engine.calls != wantEngines || f.gates.calls != wantEngines+1 || savedRetry != 1 || len(f.backend.results) != 1 {
				t.Fatalf("gate retry: engines=%d gates=%d retry=%d results=%+v", f.engine.calls, f.gates.calls, savedRetry, f.backend.results)
			}
			result := f.backend.results[0]
			if result.RevisionCount != wantRevisions || result.Completion == nil || result.Completion.Revisions == nil || *result.Completion.Revisions != wantRevisions {
				t.Fatalf("gate transport retry altered revision usage: %+v want summary=%d", result, wantRevisions)
			}
		})
	}
}
