package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

const disputeNoChange = "<weft-no-change>\n{\"version\":1,\"reason\":\"unchanged\",\"checks\":[{\"name\":\"test\",\"result\":\"pass\"}]}\n</weft-no-change>\n"

func disputeFixtureBlock(evaluationID string) string {
	return fmt.Sprintf("<weft-gate-disputes>\n{\"version\":1,\"disputes\":[{\"finding_ref\":\"%s/1\",\"claim\":\"The pinned parser accepts this.\",\"evidence\":[{\"path\":\"config.go\",\"line\":17}]}]}\n</weft-gate-disputes>\n", evaluationID)
}

func TestWorkflowDisputeEngineOutput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store executor.CheckpointStore
		edit  func(string) string
		code  string
	}{
		{name: "adjacent", code: "DISPUTE_NOT_EVALUATED"},
		{name: "ordinary_store", store: newResumeMockCheckpointStore(), code: "DISPUTE_CHECKPOINT_UNSUPPORTED"},
		{name: "scoped_store", store: newInvocationStore("dispute-tests"), code: "DISPUTE_CHECKPOINT_UNSUPPORTED"},
		{name: "unknown_key", edit: func(block string) string {
			return strings.Replace(block, `"version":1`, `"version":1,"unknown":true`, 1)
		}, code: "DISPUTE_INVALID"},
		{name: "wrong_evaluation", edit: func(string) string {
			return disputeFixtureBlock("another-evaluation")
		}, code: "DISPUTE_INVALID"},
		{name: "duplicate_key", edit: func(block string) string {
			return strings.Replace(block, `"version":1`, `"version":1,"version":1`, 1)
		}, code: "DISPUTE_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reporter := &wfMockBackend{}
			calls := 0
			engine := processObservationEngineFunc(func(_ context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
				if len(reporter.auditRecords) == 0 {
					return gate.StageOutput{Data: "original"}, nil
				}
				block := disputeFixtureBlock(reporter.auditRecords[0].EvaluationID)
				if tc.edit != nil {
					block = tc.edit(block)
				}
				return gate.StageOutput{Data: "revision\r\n" + block + disputeNoChange}, nil
			})
			runner := NewWorkflowRunner(reporter, func(string) (executor.RuntimeEngine, error) { return engine, nil },
				&wfMockProvisioner{rootDir: t.TempDir()}, &wfMockGateRunner{fn: func(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
					calls++
					if calls == 2 && output.Data.(WorkflowGateInput).Artifact != "revision\r\n"+disputeNoChange {
						t.Errorf("second gate artifact did not strip the dispute exactly: %q", output.Data.(WorkflowGateInput).Artifact)
					}
					return rejectResult(names[0], "fixture blocking finding"), nil
				}})
			runner.SetCheckpointStore(tc.store)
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
			err := runner.RunWorkflow(t.Context(), &lease)
			if calls != 2 || len(reporter.auditRecords) != 2 || len(reporter.escalateCalls) != 1 || len(reporter.completeCalls) != 0 {
				t.Fatalf("expected two evaluations and one escalation: calls=%d audits=%d escalations=%d completions=%d err=%v", calls, len(reporter.auditRecords), len(reporter.escalateCalls), len(reporter.completeCalls), err)
			}
			assertDisputeAudit(t, reporter.auditRecords[1], tc.code)
		})
	}
}

type disputeReplayReporter struct {
	resumeMockBackend
	audit []executor.GateEvaluationRecord
}

func (r *disputeReplayReporter) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	r.audit = append(r.audit, record)
	return nil
}

func TestWorkflowDisputeRefusedOnStartupReplay(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			cp := validCheckpoint(t)
			text := "revision\n" + disputeFixtureBlock("previous")
			var input any = map[string]any{
				"root": cp.WorkspacePath, "task_id": cp.TaskID, "artifact": text,
				"completion_evidence": map[string]any{"version": 1, "evaluated_pass": true},
			}
			if legacy {
				input = text
			}
			var err error
			cp.StageOutput, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			store := newResumeMockCheckpointStore()
			store.add(cp)
			reporter := &disputeReplayReporter{}
			gates := &resumeCaptureGateRunner{fn: func(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
				if output.Data.(WorkflowGateInput).Artifact != "revision\n" {
					t.Errorf("checkpoint dispute reached the replay gate artifact: %q", output.Data.(WorkflowGateInput).Artifact)
				}
				return rejectResult(names[0], "fixture blocking finding"), nil
			}}
			if err := newWorkerLoopForResume(reporter, gates, store).resumePendingCheckpoints(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(gates.calls) != 1 || len(reporter.completeCalls) != 0 || len(reporter.escalateCalls) != 1 || reporter.escalateCalls[0].event.Reason != "GATE_REJECTED_ON_RESUME" {
				t.Fatalf("unexpected replay result: gates=%v complete=%v escalations=%v", gates.calls, reporter.completeCalls, reporter.escalateCalls)
			}
			if len(reporter.audit) != 1 {
				t.Fatalf("expected one real replay evaluation audit, got %d", len(reporter.audit))
			}
			assertDisputeAudit(t, reporter.audit[0], "DISPUTE_CHECKPOINT_UNSUPPORTED")
		})
	}
}

func assertDisputeAudit(t *testing.T, record executor.GateEvaluationRecord, code string) {
	t.Helper()
	if record.Outcome != "rejected" || record.Passed || len(record.Violations) != 1 {
		t.Fatalf("blocking finding did not stand: %+v", record)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var row struct {
		Disputes   []json.RawMessage `json:"disputes"`
		Diagnostic struct {
			Code string `json:"code"`
		} `json:"dispute_diagnostic"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	if row.Diagnostic.Code != code || len(row.Disputes) != map[bool]int{true: 1}[code == "DISPUTE_NOT_EVALUATED"] {
		t.Errorf("expected %s and matching admission state in audit, got %s", code, raw)
	}
}
