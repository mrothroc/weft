package worker

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type recordedOmega struct {
	runWorkStageOmegaQuerier
	queries []OmegaQuery
}

func (q *recordedOmega) GetOmega(_ context.Context, in OmegaQuery) (float64, bool) {
	q.queries = append(q.queries, in)
	return q.omega, q.stable
}

func TestWorkflowRunner_AdhocOmegaUsesResolvedStageModel(t *testing.T) {
	for _, tc := range []struct {
		name         string
		score        float64
		stable, weak bool
	}{
		{"high", .75, true, true}, {"low", .25, true, false}, {"unstable", 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := runWorkStageCharacterizationLease(strings.Replace(runWorkStageSingleGateProcessYAML, "executor_action: implement", "executor_action: implement\n    execution: {model: selected}", 1))
			lease.Run.Placement = "adhoc"
			lease.Contract.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
			lease.Contract.Model = "baseline"
			lease.Contract.ExecutorDefaults = executor.ExecutionSettingsSnapshot{lease.RequiredEngine: {Adapter: "fixture"}}
			backend := &runWorkStageRecordingBackend{}
			eng := &wfMockEngine{output: gate.StageOutput{Stage: "work", Data: "artifact"}}
			first := true
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				if first {
					first = false
					return rejectResult(names[0], "revise"), nil
				}
				return approveResult(names[0]), nil
			}}
			r := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return eng, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
			r.executionSettingsVersion = executor.ExecutionSettingsVersion
			r.runStates = &artifactRunState{c: executor.RunStateContext{Run: lease.Run, ExecutionID: lease.ExecutionID, AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: lease.TaskID}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
			q := &recordedOmega{runWorkStageOmegaQuerier: runWorkStageOmegaQuerier{omega: tc.score, stable: tc.stable}}
			r.SetOmegaQuerier(q)
			err := r.RunWorkflow(t.Context(), &lease)
			want := OmegaQuery{TaskID: lease.TaskID, Engine: lease.RequiredEngine, Model: "selected", GateName: "gate_one"}
			if len(q.queries) != 1 || q.queries[0] != want || len(backend.auditRecords) == 0 || backend.auditRecords[0].Model != want.Model {
				t.Fatalf("queries=%+v audit=%+v err=%v", q.queries, backend.auditRecords, err)
			}
			if tc.weak {
				if !isHandledOutcome(err) || len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != "WEAK_ENGINE" || eng.executeCalls != 1 {
					t.Fatalf("escalations=%v err=%v", backend.escalateCalls, err)
				}
			} else if err != nil || len(backend.escalateCalls) != 0 || len(backend.completeCalls) != 1 || eng.executeCalls != 2 {
				t.Fatalf("expected successful retry, got %v err=%v", backend.escalateCalls, err)
			}
		})
	}
}
