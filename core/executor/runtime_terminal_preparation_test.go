package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type preparationChecker struct {
	ctx                 context.Context
	called, afterCancel bool
}

func (c *preparationChecker) CheckEscalation(string, int, string) (string, bool) {
	c.called = true
	c.afterCancel = c.ctx.Err() != nil
	return "alternate", true
}

type preparationSource struct {
	*stubTaskSource
	checker         *preparationChecker
	cancel          context.CancelFunc
	builtBeforeFail bool
	auditRecords    []GateEvaluationRecord
}

func (s *preparationSource) Escalate(ctx context.Context, token string, event EscalationEvent) error {
	s.builtBeforeFail = s.checker.called
	if err := s.stubTaskSource.Escalate(ctx, token, event); err != nil {
		return err
	}
	s.cancel()
	return nil
}
func TestRunnerRuntimeBudgetEventBuiltBeforeFail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checker := &preparationChecker{ctx: ctx}
	source := &preparationSource{stubTaskSource: &stubTaskSource{}, checker: checker, cancel: cancel}
	lease := newTestLease()
	lease.Contract.RevisionBudget = 0
	runtime := NewRunnerRuntime(lease, &stubProvisioner{}, &stubEngine{output: gate.StageOutput{Data: "done"}}, &stubGateRunner{results: []gate.RunResult{{Accepted: false, GateFamilyName: "final", Violations: []gate.Violation{{Description: "rejected"}}}}}, source)
	runtime.SetEscalationChecker(checker)
	_ = runtime.Run(ctx)
	if source.failed || !source.escalated || !checker.called {
		t.Fatal("selected escalation was not reached")
	}
	if !source.builtBeforeFail || checker.afterCancel {
		t.Error("EscalationEvent and checker must be built before the selected Escalate")
	}
}

type preparationOutputEngine struct{ release <-chan struct{} }

func (e *preparationOutputEngine) Execute(context.Context, TaskLease, *Workspace) (gate.StageOutput, error) {
	<-e.release
	return gate.StageOutput{Data: "done"}, nil
}
func (*preparationOutputEngine) OutputTail() string { return "ordinary output" }

type preparationOutputSource struct {
	*stubTaskSource
	outputEntered   chan context.Context
	outputRelease   <-chan struct{}
	completeEntered chan struct{}
	completeRelease <-chan struct{}
	auditRecords    []GateEvaluationRecord
}

func (s *preparationOutputSource) ReportOutput(ctx context.Context, _, _ string) error {
	select {
	case s.outputEntered <- ctx:
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.outputRelease:
		return nil
	}
}
func (s *preparationOutputSource) Complete(ctx context.Context, token string, result RunResult) error {
	close(s.completeEntered)
	<-s.completeRelease
	return s.stubTaskSource.Complete(ctx, token, result)
}
func TestRunnerRuntimeAdmittedOutputCancelledBeforeTerminalEntry(t *testing.T) {
	previous := OutputFlushInterval
	OutputFlushInterval = time.Millisecond
	defer func() { OutputFlushInterval = previous }()
	engine, output, complete := make(chan struct{}), make(chan struct{}), make(chan struct{})
	source := &preparationOutputSource{stubTaskSource: &stubTaskSource{}, outputEntered: make(chan context.Context, 1), outputRelease: output, completeEntered: make(chan struct{}), completeRelease: complete}
	runtime := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, &preparationOutputEngine{engine}, &stubGateRunner{}, source)
	done := make(chan error, 1)
	go func() { done <- runtime.Run(context.Background()) }()
	var outputCtx context.Context
	select {
	case outputCtx = <-source.outputEntered:
	case <-time.After(2 * time.Second):
		close(engine)
		close(output)
		close(complete)
		<-done
		t.Fatal("output provider not entered")
	}
	close(engine)
	select {
	case <-source.completeEntered:
	case <-time.After(2 * time.Second):
		close(output)
		close(complete)
		<-done
		t.Fatal("terminal provider not entered")
	}
	if outputCtx.Err() == nil {
		t.Error("already-admitted ordinary output context remains live at terminal entry")
	}
	close(output)
	close(complete)
	if err := <-done; err != nil {
		t.Fatalf("unexpected runtime result: %v", err)
	}
}

type mutablePreparationSource struct {
	*stubTaskSource
	raw          []byte
	auditRecords []GateEvaluationRecord
}

type preparationMutationAdmission struct{ mutate func() }

func (a preparationMutationAdmission) Prepare(ctx context.Context, outcome PreparedOutcome, deadline time.Time) (TerminalDelivery, error) {
	a.mutate()
	return (runnerContractAdmission{}).Prepare(ctx, outcome, deadline)
}
func TestRunnerRuntimeAllPayloadsBuiltBeforeAdmission(t *testing.T) {
	for _, path := range []string{"ack", "provision", "engine", "budget", "default"} {
		t.Run(path, func(t *testing.T) {
			lease := newTestLease()
			lease.TaskSpec = []byte(`{"a":1}`)
			lease.Contract.RevisionBudget = 0
			source := &mutablePreparationSource{stubTaskSource: &stubTaskSource{}, raw: lease.TaskSpec}
			prov := &stubProvisioner{}
			engine := &stubEngine{output: gate.StageOutput{Data: "done"}}
			gates := &stubGateRunner{}
			switch path {
			case "ack":
				source.ackErr = errors.New("ack refused")
			case "provision":
				prov.provisionErr = errors.New("provision refused")
			case "engine":
				engine.executeErr = errors.New("engine crashed")
			case "budget":
				gates.results = []gate.RunResult{{Accepted: false, GateFamilyName: "final", Violations: []gate.Violation{{Description: "rejected"}}}}
			}
			runtime := NewRunnerRuntime(lease, prov, engine, gates, source)
			runtime.SetTerminalAdmission(preparationMutationAdmission{mutate: func() { source.raw[5] = '2' }})
			if path == "default" {
				_ = runtime.escalateForHumanReview(context.Background(), "OTHER", "", nil, nil)
			} else {
				_ = runtime.Run(context.Background())
			}
			if source.raw[5] != '2' {
				t.Fatal("admission mutation was not reached")
			}
			if path == "budget" || path == "default" {
				if source.failed || !source.escalated || source.lastEscalation == nil {
					t.Fatal("selected Escalate not reached")
				}
				if string(source.lastEscalation.TaskSpec) != `{"a":1}` {
					t.Errorf("terminal payload was not frozen before admission: %s", source.lastEscalation.TaskSpec)
				}
			} else if !source.failed || source.escalated {
				t.Fatal("selected Fail not reached")
			}

		})
	}
}

func TestLegacyTerminalSequence_AckFailure(t *testing.T)       { testLegacySequence(t, "ack") }
func TestLegacyTerminalSequence_ProvisionFailure(t *testing.T) { testLegacySequence(t, "provision") }
func TestLegacyTerminalSequence_EngineCrash(t *testing.T)      { testLegacySequence(t, "engine") }
func TestLegacyTerminalSequence_BudgetExhaustion(t *testing.T) { testLegacySequence(t, "budget") }
func TestLegacyTerminalSequence_DefaultEscalationReason(t *testing.T) {
	testLegacySequence(t, "default")
}
func TestLegacyTerminalSequence_HumanReviewSingleEscalate(t *testing.T) {
	testLegacySequence(t, "human")
}
func TestLegacyTerminalSequence_GateUnavailableSingleEscalate(t *testing.T) {
	testLegacySequence(t, "unavailable")
}
func testLegacySequence(t *testing.T, path string) {
	selected := "fail"
	if path == "budget" || path == "default" || path == "human" || path == "unavailable" {
		selected = "escalate"
	}
	for _, arm := range []string{"accepted", "refused", "unknown", "unselected_refused"} {
		t.Run(arm, func(t *testing.T) {
			source := &reportTestSource{}
			cause := errors.New("report refused")
			if arm == "unknown" {
				cause = errors.New("remote commit; acknowledgment unavailable")
			}
			if arm != "accepted" {
				kind := selected
				if arm == "unselected_refused" {
					if kind == "fail" {
						kind = "escalate"
					} else {
						kind = "fail"
					}
				}
				if kind == "fail" {
					source.failErr = cause
				} else {
					source.escalateErr = cause
				}
			}
			lease := newTestLease()
			lease.Contract.RevisionBudget = 0
			prov := &stubProvisioner{}
			engine := &stubEngine{output: gate.StageOutput{Data: "done"}}
			gates := &stubGateRunner{}
			switch path {
			case "ack":
				source.ackErr = errors.New("ack failed")
			case "provision":
				prov.provisionErr = errors.New("provision failed")
			case "engine":
				engine.executeErr = errors.New("engine failed")
			case "budget":
				gates.results = []gate.RunResult{{Accepted: false, Violations: []gate.Violation{{Description: "rejected"}}}}
			}
			runtime := NewRunnerRuntime(lease, prov, engine, gates, source)
			var err error
			switch path {
			case "default":
				err = runtime.escalateForHumanReview(context.Background(), "OTHER", "", nil, nil)
			case "human":
				err = runtime.escalateForHumanReview(context.Background(), EscalationReasonHumanReviewRequest, "", nil, nil)
			case "unavailable":
				err = runtime.escalateForHumanReview(context.Background(), EscalationReasonGateUnavailable, "", nil, nil)
			default:
				err = runtime.Run(context.Background())
			}
			if strings.Join(source.calls, ",") != selected {
				t.Errorf("terminal report order/count changed: got %v want %s", source.calls, selected)
			}
			if arm == "refused" || arm == "unknown" {
				var report *TerminalReportError
				if !errors.As(err, &report) || string(report.Report) != selected || !errors.Is(err, cause) {
					t.Errorf("refusal lost its typed cause: %v", err)
				}
			} else if !isHandledOutcome(err) {
				t.Errorf("selected report did not retain handled result: %v", err)
			}
			if engine.callCount > 1 {
				t.Error("terminal outcome admitted another execution")
			}
		})
	}
}

type preparationOptionalOutput struct{ TaskSource }

func (preparationOptionalOutput) ReportOutput(context.Context, string, string) error { return nil }
func TestRunnerRuntimeTerminalPreparationPreservesOptionalMethods(t *testing.T) {
	for _, audit := range []bool{false, true} {
		for _, output := range []bool{false, true} {
			t.Run(fmt.Sprintf("audit_%t_output_%t", audit, output), func(t *testing.T) {
				var source TaskSource = &stubTaskSource{}
				if audit {
					source = &reportTestSource{}
				}
				if output {
					if audit {
						source = struct {
							TaskSource
							GateEvaluationRecorder
							OutputReporter
						}{source, source.(GateEvaluationRecorder), preparationOptionalOutput{source}}
					} else {
						source = preparationOptionalOutput{source}
					}
				}
				runtime := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, &stubEngine{output: gate.StageOutput{Data: "done"}}, &stubGateRunner{}, source)
				// Exercise finalization directly; absent audit remains a capability control.
				runtime.ensureFinalizer(context.Background())
				if err := runtime.finalizer.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true}}}); err != nil {
					t.Fatal(err)
				}
				_, hasAudit := runtime.taskSource.(GateEvaluationRecorder)
				_, hasOutput := runtime.taskSource.(OutputReporter)
				if hasAudit != audit || hasOutput != output {
					t.Errorf("terminal facade changed optional support: audit=%t output=%t", hasAudit, hasOutput)
				}
			})
		}
	}
}

type mutableEventPreparationSource struct {
	*stubTaskSource
	options  []string
	metadata map[string]string
}

func TestRunnerRuntimeEventOptionsAndMetadataFrozenBeforeFail(t *testing.T) {
	options := []string{"original"}
	metadata := map[string]string{"note": "original"}
	source := &mutableEventPreparationSource{stubTaskSource: &stubTaskSource{}, options: options, metadata: metadata}
	runtime := NewRunnerRuntime(newTestLease(), &stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, source)
	runtime.SetTerminalAdmission(preparationMutationAdmission{mutate: func() { source.options[0] = "changed"; source.metadata["note"] = "changed" }})
	if err := runtime.escalateForHumanReview(context.Background(), EscalationReasonBudgetExhausted, "question", options, metadata); !isHandledOutcome(err) {
		t.Fatal(err)
	}
	if options[0] != "changed" || metadata["note"] != "changed" {
		t.Fatal("admission mutation was not reached")
	}
	if source.failed || !source.escalated {
		t.Fatal("event must select one Escalate")
	}
	if source.lastEscalation == nil || source.lastEscalation.Options[0] != "original" || source.lastEscalation.Metadata["note"] != "original" {
		t.Error("event options or metadata changed after preparation")
	}
}

func (s *preparationSource) RecordGateEvaluation(_ context.Context, record GateEvaluationRecord) error {
	s.auditRecords = append(s.auditRecords, record)
	return nil
}

func (s *preparationOutputSource) RecordGateEvaluation(_ context.Context, record GateEvaluationRecord) error {
	s.auditRecords = append(s.auditRecords, record)
	return nil
}

func (s *mutablePreparationSource) RecordGateEvaluation(_ context.Context, record GateEvaluationRecord) error {
	s.auditRecords = append(s.auditRecords, record)
	return nil
}
