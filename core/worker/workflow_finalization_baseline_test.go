package worker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkflowFinalizationBaseline(t *testing.T) {
	for _, path := range []string{"complete", "failure", "budget", "human", "mixed_standalone", "mixed_managed", "standalone_error", "managed_error", "refused_fallback"} {
		t.Run(path, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			cause := errors.New("baseline execution failure")
			managed := path == "managed_error" || path == "mixed_managed"
			switch path {
			case "failure":
				f.lease.Workflow.ProcessYAML = workflowContractFailureProcess()
			case "budget":
				f.gates.fn = func(_ context.Context, names []string, _ int) (*gate.RunResult, error) {
					return workflowContractReject(names[0]), nil
				}
			case "human", "mixed_standalone", "mixed_managed":
				f.lease.Contract.RevisionBudget = 2
				f.gates.fn = func(_ context.Context, names []string, call int) (*gate.RunResult, error) {
					if call > 1 {
						return approveResult(names[0]), nil
					}
					r := workflowContractReject(names[0])
					r.Annotations = []any{"HUMAN_DECISION"}
					if path != "human" {
						r.Violations = append(r.Violations, gate.Violation{Description: "autofix finding"})
						r.Annotations = append(r.Annotations, "AUTO_FIX")
					}
					return r, nil
				}
			case "standalone_error", "managed_error":
				f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
					return gate.StageOutput{}, cause
				}
			case "refused_fallback":
				f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) { return nil, cause }
				f.backend.reportErr["fail"] = cause
			}
			var err error
			if path == "mixed_managed" || path == "refused_fallback" {
				err = f.loop(managed, nil).runTask(context.Background(), f.lease)
			} else {
				err = f.runner(managed, nil).RunWorkflow(context.Background(), f.lease)
			}
			switch path {
			case "complete", "failure":
				kind := "complete"
				if path == "failure" {
					kind = "fail"
					assertHandled(t, err)
					if len(f.backend.reasons) != 1 || !strings.HasPrefix(f.backend.reasons[0], "WORKFLOW_TERMINAL_FAILURE") {
						t.Fatalf("failure reasons=%v", f.backend.reasons)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				f.trace.wantReports(t, kind)
				if f.backend.bounds[kind] <= 0 || f.backend.bounds[kind] > executor.TerminalDrainBudget {
					t.Fatalf("standalone report lacks bounded delivery deadline: %v", f.backend.bounds[kind])
				}
				f.trace.before(t, kind, "cleanup")
				f.evidence(t, false, false)
			case "budget", "human":
				assertHandled(t, err)
				f.trace.wantReports(t, "escalate")
				if f.engine.calls != 1 || len(f.backend.events) != 1 || f.backend.events[0].RevisionCount != 0 {
					t.Fatalf("escalation executions=%d events=%+v", f.engine.calls, f.backend.events)
				}
				wantReason := executor.EscalationReasonBudgetExhausted
				if path == "human" {
					wantReason = executor.EscalationReasonHumanReviewRequest
				}
				if f.backend.events[0].Reason != wantReason {
					t.Fatalf("escalation reason=%s want=%s", f.backend.events[0].Reason, wantReason)
				}
				f.evidence(t, true, false)
			case "mixed_standalone", "mixed_managed":
				assertHandled(t, err)
				f.trace.wantReports(t, "escalate")
				if f.engine.calls != 1 || len(f.backend.records) != 1 || len(f.backend.results) != 0 || len(f.engine.specs) != 1 {
					t.Fatalf("ordinary work after escalation: executions=%d records=%d results=%+v specs=%q", f.engine.calls, len(f.backend.records), f.backend.results, f.engine.specs)
				}
				f.evidence(t, true, false)
			case "standalone_error", "managed_error":
				if !errors.Is(err, cause) {
					t.Fatalf("execution cause lost: %v", err)
				}
				f.trace.wantReports(t)
				f.evidence(t, true, true)
			case "refused_fallback":
				assertTerminalError(t, err, "fail", cause)
				f.trace.wantReports(t, "fail")
				if slices.Contains(f.trace.snapshot(), "cleanup") {
					t.Fatal("refused fallback cleaned workspace")
				}
				f.evidence(t, true, true)
			}
		})
	}
}
