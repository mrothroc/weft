package worker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
)

func disputeProcessLease() executor.TaskLease {
	lease := newTestLease("fixture", "work", "done")
	lease.Contract.RevisionBudget = 1
	lease.Workflow.ProcessYAML = `
process: {name: fixture}
initial: work
states:
  - {name: work, executor_action: implement}
  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: work, to: [done]}
gate_bindings:
  - {transition: {from: work, to: done}, gate: fixture_review, auto: false}
gates: {fixture_review: {}}
`
	return lease
}

func disputeRevisionEngine(reporter *wfMockBackend, extra func() string) executor.RuntimeEngine {
	return processObservationEngineFunc(func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		if len(reporter.auditRecords) == 0 {
			return gate.StageOutput{Data: "original"}, nil
		}
		return gate.StageOutput{Data: "revision\r\n" + disputeFixtureBlock(reporter.auditRecords[0].EvaluationID) + extra()}, nil
	})
}

func disputeRunner(reporter *wfMockBackend, engine executor.RuntimeEngine, gateFn func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error)) *WorkflowRunner {
	return NewWorkflowRunner(reporter, func(string) (executor.RuntimeEngine, error) { return engine, nil },
		&wfMockProvisioner{rootDir: "/workspace"}, &wfMockGateRunner{fn: gateFn})
}

func TestCheckpointedRunAcceptsDisputeAfterHardening(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store func() executor.CheckpointStore
		scope bool
	}{
		{name: "ordinary_store", store: func() executor.CheckpointStore { return newResumeMockCheckpointStore() }},
		{name: "scoped_store", store: func() executor.CheckpointStore { return newInvocationStore("dispute-hardening") }, scope: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := tc.store()
			reporter := &wfMockBackend{}
			var gotDisputes int
			var guardPersisted bool
			runner := disputeRunner(reporter, disputeRevisionEngine(reporter, func() string { return disputeNoChange }), func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				if len(reporter.auditRecords) == 0 {
					return rejectResult(names[0], "fixture blocking finding"), nil
				}
				dispatch := executor.GateDisputeDispatchFromContext(ctx, names[0])
				if dispatch != nil {
					gotDisputes = len(dispatch.Disputes)
				}
				if tc.scope {
					invs := invocationsSaved(store.(*invocationStore))
					if len(invs) == 0 || invs[len(invs)-1].DisputeDigest == "" {
						t.Errorf("dispute invocation was not persisted with a digest: %+v", invs)
					}
				}
				cp, err := store.LoadCheckpoint(ctx, runnerLeaseTaskID)
				if err == nil && cp != nil && cp.DisputeGuard != nil {
					guardPersisted = true
				}
				return rejectResult(names[0], "fixture blocking finding"), nil
			})
			runner.SetCheckpointStore(store)
			lease := disputeProcessLease()
			if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
				// escalation is an accepted handled outcome for this fixture.
				var handled *executor.HandledRunError
				if !errors.As(err, &handled) {
					t.Fatal(err)
				}
			}
			if gotDisputes != 1 {
				t.Fatalf("dispute dispatch count = %d, want 1", gotDisputes)
			}
			if !guardPersisted {
				t.Fatal("dispute guard was not persisted before the dispute-enabled rerun")
			}
		})
	}
}

const runnerLeaseTaskID = "test-task-123"

type failDisputeAuditBackend struct {
	wfMockBackend
	failAt int
	mu     sync.Mutex
	n      int
}

func (b *failDisputeAuditBackend) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	b.mu.Lock()
	b.n++
	n := b.n
	b.mu.Unlock()
	if n == b.failAt {
		return errors.New("audit unavailable")
	}
	b.wfMockBackend.mu.Lock()
	b.auditRecords = append(b.auditRecords, record)
	b.wfMockBackend.mu.Unlock()
	return nil
}

func TestDisputeCheckpointGuardHoldsOnResume(t *testing.T) {
	store := newInvocationStore("dispute-guard-resume")
	reporter := &failDisputeAuditBackend{failAt: 2}
	calls := 0
	engine := processObservationEngineFunc(func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		reporter.mu.Lock()
		n := len(reporter.wfMockBackend.auditRecords)
		reporter.mu.Unlock()
		if n == 0 {
			return gate.StageOutput{Data: "original"}, nil
		}
		return gate.StageOutput{Data: "revision\r\n" + disputeFixtureBlock(reporter.wfMockBackend.auditRecords[0].EvaluationID) + disputeNoChange}, nil
	})
	runner := NewWorkflowRunner(reporter, func(string) (executor.RuntimeEngine, error) { return engine, nil },
		&wfMockProvisioner{rootDir: "/workspace"}, &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
			calls++
			return rejectResult(names[0], "fixture blocking finding"), nil
		}})
	runner.SetCheckpointStore(store)
	lease := disputeProcessLease()
	if err := runner.RunWorkflow(t.Context(), &lease); err == nil {
		t.Fatal("interrupted adjudication returned nil")
	}
	if calls != 2 {
		t.Fatalf("workflow gate calls = %d, want 2", calls)
	}
	cp, err := store.LoadCheckpoint(t.Context(), lease.TaskID)
	if err != nil {
		t.Fatalf("checkpoint missing after interrupted adjudication: %v", err)
	}
	if cp.DisputeGuard == nil || cp.DisputeGuard.SourceEvaluationID == "" || len(cp.DisputeGuard.Disputes) != 1 {
		t.Fatalf("checkpoint did not retain the dispute guard: %+v", cp.DisputeGuard)
	}
	if len(reporter.wfMockBackend.auditRecords) != 1 {
		t.Fatalf("expected the pre-dispute audit only, got %d", len(reporter.wfMockBackend.auditRecords))
	}

	resumeReporter := &wfMockBackend{}
	resumeGates := &resumeCaptureGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return rejectResult(names[0], "fixture blocking finding"), nil
	}}
	if err := newWorkerLoopForResume(resumeReporter, resumeGates, store).resumePendingCheckpoints(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(resumeGates.calls) != 0 || len(resumeReporter.completeCalls) != 0 || len(resumeReporter.escalateCalls) != 0 {
		t.Fatalf("resume settled an outstanding dispute guard: gates=%d complete=%d escalate=%d", len(resumeGates.calls), len(resumeReporter.completeCalls), len(resumeReporter.escalateCalls))
	}
	if store.count() != 1 {
		t.Fatalf("checkpoint holding dispute guard was not retained: count=%d", store.count())
	}

	// Mutation check: once the guard is removed the same checkpoint settles.
	cleared := *cp
	cleared.DisputeGuard = nil
	if cleared.ExecutionID == "" {
		cleared.ExecutionID = "resume-execution"
	}
	cleared.WorkspacePath = t.TempDir()
	clearStore := newInvocationStore("dispute-guard-clear")
	clearStore.add(cleared)
	clearReporter := &wfMockBackend{}
	if err := newWorkerLoopForResume(clearReporter, &resumeCaptureGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}, clearStore).resumePendingCheckpoints(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(clearReporter.completeCalls) != 1 && len(clearReporter.escalateCalls) == 0 {
		t.Fatalf("control without guard did not settle: complete=%d escalate=%d", len(clearReporter.completeCalls), len(clearReporter.escalateCalls))
	}
}

func TestDisputeAcknowledgementWithdrawal(t *testing.T) {
	reporter := &wfMockBackend{}
	var providedRef string
	runner := disputeRunner(reporter, disputeRevisionEngine(reporter, func() string { return disputeNoChange }), func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(reporter.auditRecords) == 0 {
			return rejectResult(names[0], "fixture blocking finding"), nil
		}
		dispatch := executor.GateDisputeDispatchFromContext(ctx, names[0])
		if dispatch == nil || len(dispatch.Disputes) != 1 {
			t.Fatalf("dispute not delivered to the target gate: %+v", dispatch)
		}
		providedRef = dispatch.Disputes[0].FindingRef
		return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{
			GateName: names[0], Passed: true,
			DisputeAcknowledgements: []coreresult.DisputeAcknowledgement{{
				DisputeID: providedRef, ReviewedHead: "reviewed-head", Resolution: coreresult.DisputeResolutionWithdrawn, Reason: "The pinned parser accepts this.",
			}},
		}}}, nil
	})
	if err := runner.RunWorkflow(t.Context(), func() *executor.TaskLease { l := disputeProcessLease(); return &l }()); err != nil {
		var handled *executor.HandledRunError
		if !errors.As(err, &handled) {
			t.Fatal(err)
		}
	}
	if len(reporter.completeCalls) != 1 || len(reporter.escalateCalls) != 0 {
		t.Fatalf("withdrawal did not advance: complete=%d escalate=%d audits=%d", len(reporter.completeCalls), len(reporter.escalateCalls), len(reporter.auditRecords))
	}
	if len(reporter.auditRecords) != 2 {
		t.Fatalf("audit records = %d, want 2", len(reporter.auditRecords))
	}
	record := reporter.auditRecords[1]
	if record.Outcome != executor.GateEvaluationOutcomePassed || !record.Passed || record.ReviewedHead != "reviewed-head" {
		t.Fatalf("withdrawn adjudication record = %+v", record)
	}
	if len(record.Disputes) != 1 {
		t.Fatalf("withdrawn dispute audit missing: %+v", record.Disputes)
	}
	item := record.Disputes[0]
	if item.FindingRef != providedRef || item.EvaluationStatus != "withdrawn" || item.Resolution != coreresult.DisputeResolutionWithdrawn || item.Reason != "The pinned parser accepts this." || item.ReviewedHead != "reviewed-head" {
		t.Fatalf("withdrawn audit = %+v", item)
	}
}

func TestDisputeAcknowledgementUpheldEscalates(t *testing.T) {
	reporter := &wfMockBackend{}
	var providedRef string
	runner := disputeRunner(reporter, disputeRevisionEngine(reporter, func() string { return disputeNoChange }), func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(reporter.auditRecords) == 0 {
			return rejectResult(names[0], "fixture blocking finding"), nil
		}
		dispatch := executor.GateDisputeDispatchFromContext(ctx, names[0])
		if dispatch == nil || len(dispatch.Disputes) != 1 {
			t.Fatalf("dispute not delivered: %+v", dispatch)
		}
		providedRef = dispatch.Disputes[0].FindingRef
		result := rejectResult(names[0], "fixture blocking finding")
		result.Results[0].DisputeAcknowledgements = []coreresult.DisputeAcknowledgement{{
			DisputeID: providedRef, ReviewedHead: "reviewed-head", Resolution: coreresult.DisputeResolutionUpheld, Reason: "Finding stands.",
		}}
		return result, nil
	})
	if err := runner.RunWorkflow(t.Context(), func() *executor.TaskLease { l := disputeProcessLease(); return &l }()); err == nil {
		t.Fatal("upheld dispute did not escalate")
	}
	if len(reporter.escalateCalls) != 1 || len(reporter.completeCalls) != 0 {
		t.Fatalf("upheld dispute outcome: escalate=%d complete=%d", len(reporter.escalateCalls), len(reporter.completeCalls))
	}
	event := reporter.escalateCalls[0].event
	if event.Reason != executor.EscalationReasonHumanReviewRequest || event.Metadata["dispute_ids"] != providedRef || event.Metadata["reviewed_head"] != "reviewed-head" || event.Metadata["evaluation_id"] == "" {
		t.Fatalf("upheld escalation event = %+v", event)
	}
	if len(reporter.auditRecords) != 2 {
		t.Fatalf("audit records = %d, want 2", len(reporter.auditRecords))
	}
	record := reporter.auditRecords[1]
	if record.Outcome != executor.GateEvaluationOutcomeRejected || record.PolicyAction != "escalate" || len(record.Disputes) != 1 || record.Disputes[0].EvaluationStatus != "upheld" || record.Disputes[0].Resolution != coreresult.DisputeResolutionUpheld {
		t.Fatalf("upheld audit record = %+v", record)
	}
}

func TestDisputeAcknowledgementCorrelation(t *testing.T) {
	original := gate.Violation{Description: "fixture blocking finding", Severity: "high"}
	source := executor.GateEvaluationRecord{EvaluationID: "eval-1", GateName: "code_review", FromState: "work", ToState: "done", Violations: []gate.Violation{original}, Provider: "prov"}
	request := executor.GateDisputeDispatch{GateName: "code_review", ProviderID: "prov", Disputes: []executor.GateDispute{{FindingRef: "eval-1/1", Claim: "wrong", Evidence: []executor.GateDisputeEvidence{{Path: "config.go", Line: 17}}}}}
	validAck := func(res string) coreresult.DisputeAcknowledgement {
		return coreresult.DisputeAcknowledgement{DisputeID: "eval-1/1", ReviewedHead: "head", Resolution: res, Reason: "reviewed"}
	}
	for _, tc := range []struct {
		name       string
		outcome    string
		passed     bool
		violations []gate.Violation
		provider   string
		head       string
		acks       []coreresult.DisputeAcknowledgement
		reqProv    string
		wantEsc    bool
		wantRes    bool
	}{
		{name: "unknown_id", outcome: executor.GateEvaluationOutcomePassed, passed: true, head: "head", acks: []coreresult.DisputeAcknowledgement{{DisputeID: "eval-1/2", ReviewedHead: "head", Resolution: coreresult.DisputeResolutionWithdrawn, Reason: "reviewed"}}, wantEsc: true},
		{name: "duplicate_ack", outcome: executor.GateEvaluationOutcomePassed, passed: true, head: "head", acks: []coreresult.DisputeAcknowledgement{validAck(coreresult.DisputeResolutionWithdrawn), validAck(coreresult.DisputeResolutionWithdrawn)}, wantEsc: true},
		{name: "wrong_head", outcome: executor.GateEvaluationOutcomePassed, passed: true, head: "head", acks: []coreresult.DisputeAcknowledgement{{DisputeID: "eval-1/1", ReviewedHead: "other", Resolution: coreresult.DisputeResolutionWithdrawn, Reason: "reviewed"}}, wantEsc: true},
		{name: "withdrawn_while_present", outcome: executor.GateEvaluationOutcomeRejected, violations: []gate.Violation{original}, head: "head", acks: []coreresult.DisputeAcknowledgement{validAck(coreresult.DisputeResolutionWithdrawn)}, wantEsc: true},
		{name: "approval_without_ack", outcome: executor.GateEvaluationOutcomePassed, passed: true, head: "head", wantEsc: true},
		{name: "provider_mismatch", outcome: executor.GateEvaluationOutcomePassed, passed: true, head: "head", provider: "other", acks: []coreresult.DisputeAcknowledgement{validAck(coreresult.DisputeResolutionWithdrawn)}, wantEsc: true},
		{name: "withdrawn", outcome: executor.GateEvaluationOutcomePassed, passed: true, head: "head", acks: []coreresult.DisputeAcknowledgement{validAck(coreresult.DisputeResolutionWithdrawn)}, wantRes: true},
		{name: "upheld", outcome: executor.GateEvaluationOutcomeRejected, violations: []gate.Violation{original}, head: "head", acks: []coreresult.DisputeAcknowledgement{validAck(coreresult.DisputeResolutionUpheld)}, wantEsc: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := workflowDispute{source: source, request: request}
			if tc.reqProv != "" {
				d.request.ProviderID = tc.reqProv
			}
			provider := tc.provider
			if provider == "" {
				provider = "prov"
			}
			passed := tc.passed
			record := executor.GateEvaluationRecord{
				EvaluationID: "eval-2", GateName: "code_review", FromState: "work", ToState: "done",
				Outcome: tc.outcome, Passed: tc.passed, EvaluatedPass: &passed, Violations: tc.violations,
				ReviewedHead: tc.head, Provider: provider, DisputeAcknowledgements: tc.acks,
				PolicyAction: "pass", DisputeDiagnostic: nil,
			}
			if tc.outcome == executor.GateEvaluationOutcomeRejected {
				record.PolicyAction = "escalate"
			}
			d.audit(&record)
			if d.requiresEscalation() != tc.wantEsc || d.resolved != tc.wantRes {
				t.Fatalf("audit outcome escalate=%v resolved=%v, want %v/%v; record=%+v", d.requiresEscalation(), d.resolved, tc.wantEsc, tc.wantRes, record)
			}
			if d.requiresEscalation() && tc.outcome == executor.GateEvaluationOutcomePassed {
				if record.Passed || record.Outcome != executor.GateEvaluationOutcomeError || record.ErrorClass != "DISPUTE_NOT_EVALUATED" || record.DisputeDiagnostic == nil || record.DisputeDiagnostic.Code != "DISPUTE_NOT_EVALUATED" {
					t.Fatalf("unrefused approval was not rewritten to passed=false error: %+v", record)
				}
			}
			if len(record.Disputes) != 1 {
				t.Fatalf("dispute audit missing: %+v", record.Disputes)
			}
		})
	}
}

func TestDisputeRevisionCarriesFindingRef(t *testing.T) {
	reporter := &wfMockBackend{}
	var revision string
	runner := disputeRunner(reporter, processObservationEngineFunc(func(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		if len(reporter.auditRecords) == 0 {
			return gate.StageOutput{Data: "original"}, nil
		}
		revision = string(lease.TaskSpec)
		return gate.StageOutput{Data: "revision\r\n" + disputeFixtureBlock(reporter.auditRecords[0].EvaluationID) + disputeNoChange}, nil
	}), func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if len(reporter.auditRecords) == 0 {
			return rejectResult(names[0], "fixture blocking finding"), nil
		}
		dispatch := executor.GateDisputeDispatchFromContext(ctx, names[0])
		if dispatch == nil || len(dispatch.Disputes) != 1 {
			t.Fatalf("dispute not delivered: %+v", dispatch)
		}
		return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{GateName: names[0], Passed: true, DisputeAcknowledgements: []coreresult.DisputeAcknowledgement{{DisputeID: dispatch.Disputes[0].FindingRef, ReviewedHead: "head", Resolution: coreresult.DisputeResolutionWithdrawn, Reason: "reviewed"}}}}}, nil
	})
	if err := runner.RunWorkflow(t.Context(), func() *executor.TaskLease { l := disputeProcessLease(); return &l }()); err != nil {
		var handled *executor.HandledRunError
		if !errors.As(err, &handled) {
			t.Fatal(err)
		}
	}
	ref := reporter.auditRecords[0].EvaluationID + "/1"
	if !strings.Contains(revision, `"finding_ref":"`+ref+`"`) {
		t.Fatalf("revision spec lacks finding_ref %q: %s", ref, revision)
	}
}
