package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestNotApplicableGateAuditAndResume(t *testing.T) {
	var skipped gate.GateResult
	if err := json.Unmarshal([]byte(`{"GateName":"fixture","Passed":false,"not_applicable":true,"reason":"no input"}`), &skipped); err != nil {
		t.Fatal(err)
	}
	t.Run("merge", func(t *testing.T) {
		run := gate.RunResult{Accepted: true}
		run.Merge(skipped)
		if !run.Accepted || run.Results[0].Passed || run.Reason != "no input" {
			t.Fatalf("not-applicable gate must permit advancement without passing: %+v", run)
		}
		run.Merge(gate.GateResult{GateName: "other", Reason: "rejected"})
		if run.Accepted || run.Reason != "rejected" {
			t.Fatalf("applicable rejection must block: %+v", run)
		}
	})
	t.Run("metrics", func(t *testing.T) {
		metrics := gate.NewMetricsCollector()
		metrics.Record([]gate.GateResult{{GateName: skipped.GateName, Violations: []gate.Violation{{Type: "problem"}}}})
		metrics.Record([]gate.GateResult{skipped})
		if got := metrics.CoverageMatrix()[skipped.GateName]["problem"]; got != 1 {
			t.Fatalf("not-applicable result counted as a verdict sample: %v", got)
		}
	})
	t.Run("checkpoint", func(t *testing.T) {
		cp := validCheckpoint(t)
		cp.PassedGates = []gate.GateResult{skipped}
		cp.GateNames = []string{"fixture"}
		store := newResumeMockCheckpointStore()
		backend := &resumeMockBackend{}
		calls := 0
		runner := applicabilityRunner(func() *gate.RunResult {
			calls++
			return &gate.RunResult{Accepted: true}
		})
		loop := newWorkerLoopForResume(backend, runner, store)
		store.add(cp)
		if err := loop.resumePendingCheckpoints(t.Context()); err != nil {
			t.Fatal(err)
		}
		if calls != 0 || len(backend.completeCalls) != 1 ||
			len(backend.lastCompleteResult.GateResults) != 1 || backend.lastCompleteResult.GateResults[0].Passed {
			t.Fatalf("checkpoint re-evaluated a settled skip: calls=%d result=%+v", calls, backend.lastCompleteResult)
		}
	})
	t.Run("audit", func(t *testing.T) {
		run := &gate.RunResult{Accepted: true, Reason: "no input", Results: []gate.GateResult{skipped}}
		backend := new(applicabilityAudit)
		worker := WorkflowRunner{reporter: backend}
		if err := worker.recordWorkflowGateEvaluation(t.Context(), &executor.TaskLease{TaskID: "fixture"}, "work", "done", "fixture", 0, run, nil); err != nil {
			t.Fatal(err)
		}
		got := backend.record
		if got.Outcome != "not_applicable" || got.Passed || got.PolicyAction != "continue" || got.Attempt != 1 || got.GateReason != "no input" {
			t.Fatalf("want not-applicable audit, got %+v", got)
		}
		backend.err = errors.New("refused receipt")
		var recovery *executor.GateEvaluationRecoveryError
		if err := worker.recordWorkflowGateEvaluation(t.Context(), &executor.TaskLease{TaskID: "fixture"}, "work", "done", "fixture", 0, run, nil); !errors.As(err, &recovery) {
			t.Fatalf("audit refusal must block advancement: %v", err)
		}
	})
}

type applicabilityRunner func() *gate.RunResult

func (run applicabilityRunner) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return run(), nil
}

type applicabilityAudit struct {
	executor.TaskSource
	record executor.GateEvaluationRecord
	err    error
}

func (a *applicabilityAudit) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	a.record = record
	return a.err
}
