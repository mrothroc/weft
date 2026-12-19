package worker

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestUnsupportedDisputeKeepsRevisionBudget(t *testing.T) {
	for _, pass := range []bool{false, true} {
		reporter := &wfMockBackend{}
		store := newInvocationStore("unsupported-dispute")
		calls := 0
		runner := disputeRunner(reporter, processObservationEngineFunc(func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			text := "work"
			if len(reporter.auditRecords) == 1 {
				text += "\n" + disputeFixtureBlock(reporter.auditRecords[0].EvaluationID)
			}
			return gate.StageOutput{Data: text}, nil
		}), func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
			calls++
			RecordGateDisputeRoute(ctx, names[0], "local")
			if executor.GateDisputeDispatchFromContext(ctx, names[0]) != nil {
				t.Fatal("refused block reached gate")
			}
			if pass && calls == 3 {
				return approveResult(names[0]), nil
			}
			return rejectResult(names[0], "still blocking"), nil
		})
		runner.SetCheckpointStore(store)
		lease := disputeProcessLease()
		lease.Contract.RevisionBudget = 2
		err := runner.RunWorkflow(t.Context(), &lease)
		rows := reporter.auditRecords
		if calls != 3 || len(rows) != 3 || rows[2].DisputeDiagnostic != nil {
			t.Fatalf("calls=%d records=%+v err=%v", calls, rows, err)
		}
		assertDisputeAudit(t, rows[1], "DISPUTE_ROUTE_UNSUPPORTED")
		if pass {
			if err != nil || len(reporter.completeCalls) != 1 || len(reporter.escalateCalls) != 0 {
				t.Fatalf("expected completion, got %v", err)
			}
		} else {
			assertHandled(t, err)
			if len(reporter.escalateCalls) != 1 || reporter.escalateCalls[0].event.Reason != executor.EscalationReasonBudgetExhausted {
				t.Fatalf("expected budget exhaustion: %+v", reporter.escalateCalls)
			}
		}
		if len(invocationsSaved(store)) == 0 {
			t.Fatal("no invocation captured")
		}
		for _, cp := range store.saved() {
			if cp.DisputeGuard != nil {
				t.Fatal("refusal created guard")
			}
			for _, inv := range cp.Invocations {
				if inv.DisputeDigest != "" {
					t.Fatal("refusal changed invocation identity")
				}
			}
		}
	}
}

func TestWorkflowDisputeRouteIsolation(t *testing.T) {
	reporter := &wfMockBackend{}
	var specs []string
	runner := disputeRunner(reporter, processObservationEngineFunc(func(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		specs = append(specs, string(l.TaskSpec))
		text := "work"
		if len(specs) == 3 {
			text += "\n" + disputeFixtureBlock(reporter.auditRecords[2].EvaluationID)
		}
		return gate.StageOutput{Data: text}, nil
	}), func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		name := names[0]
		if name == "fixture_review" {
			RecordGateDisputeRoute(ctx, name, "review")
			if len(specs) == 1 {
				return rejectResult(name, "review finding"), nil
			}
		} else {
			RecordGateDisputeRoute(ctx, name, "local")
			if len(specs) == 2 {
				return rejectResult(name, "local finding"), nil
			}
		}
		return approveResult(name), nil
	})
	lease := disputeProcessLease()
	lease.TaskSpec = []byte("plain text")
	lease.Contract.RevisionBudget = 2
	lease.Workflow.ProcessYAML = strings.Replace(lease.Workflow.ProcessYAML, "gates: {fixture_review: {}}", `  - {transition: {from: work, to: done}, gate: second, auto: false}
gates: {fixture_review: {}, second: {}}`, 1)
	if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
		t.Fatal(err)
	}
	if len(specs) != 3 || !strings.Contains(specs[1], disputeOpen) || strings.Contains(specs[2], disputeOpen) || !strings.Contains(specs[2], "local finding") {
		t.Fatalf("retry prompts: %q", specs)
	}
	rows := reporter.auditRecords
	if len(rows) != 5 || rows[3].DisputeDiagnostic == nil || rows[3].DisputeDiagnostic.GateName != "second" || rows[3].DisputeDiagnostic.EvaluationID != rows[2].EvaluationID || rows[4].DisputeDiagnostic != nil {
		t.Fatalf("refusal attribution: %+v", rows)
	}
}

func TestAutoGateLocalRewindOmitsDispute(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Workflow.ProcessYAML = workflowContractAutoRewind
	f.lease.Contract.RevisionBudget = 1
	f.gates.fn = func(ctx context.Context, names []string, _ int) (*gate.RunResult, error) {
		if names[0] == "revision-check" {
			return approveResult(names[0]), nil
		}
		RecordGateDisputeRoute(ctx, names[0], "local")
		return workflowContractReject(names[0]), nil
	}
	assertHandled(t, f.runner(false, nil).RunWorkflow(t.Context(), f.lease))
	if len(f.engine.specs) != 2 || !strings.Contains(string(f.engine.specs[1]), "rejection feedback") || strings.Contains(string(f.engine.specs[1]), "You may dispute") {
		t.Fatalf("auto feedback: %q", f.engine.specs)
	}
}

func TestUnsupportedDisputeAuditRecoveryAfterGateRetry(t *testing.T) {
	reporter := &failDisputeAuditBackend{failAt: 2}
	engine := disputeRevisionEngine(&reporter.wfMockBackend, func() string { return "" })
	calls := 0
	gates := &wfMockGateRunner{fn: func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		calls++
		if calls == 1 {
			RecordGateDisputeRoute(ctx, names[0], "review")
			return nil, context.DeadlineExceeded
		}
		RecordGateDisputeRoute(ctx, names[0], "local")
		if calls == 2 {
			return rejectResult(names[0], "blocking"), nil
		}
		if executor.GateDisputeDispatchFromContext(ctx, names[0]) != nil {
			t.Fatal("timed-out review route leaked into local retry")
		}
		return approveResult(names[0]), nil
	}}
	runner := NewWorkflowRunner(reporter, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	runner.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })
	lease := disputeProcessLease()
	err := runner.RunWorkflow(t.Context(), &lease)
	var recovery *executor.GateEvaluationRecoveryError
	if !errors.As(err, &recovery) || calls != 3 || len(reporter.completeCalls)+len(reporter.escalateCalls)+len(reporter.failCalls) != 0 {
		t.Fatalf("calls=%d recovery=%v", calls, err)
	}
}

func TestDisputeRoutesDocumented(t *testing.T) {
	raw, err := os.ReadFile("../../docs/architecture/runner-contract.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(raw), "## Gate finding disputes")
	section, _, _ = strings.Cut(section, "\n## ")
	for _, want := range []string{"`review`", "`local`", "`gates`", "DISPUTE_ROUTE_UNSUPPORTED"} {
		if !ok || !strings.Contains(section, want) {
			t.Errorf("dispute contract lacks %q", want)
		}
	}
}
