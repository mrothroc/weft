package worker

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkflowTerminalGateEvidence(t *testing.T) {
	snapshot := &executor.WorkspaceGateSnapshot{
		Managed: true, ResultRef: executor.WorkspaceResultRef{HeadCommit: "head-one"},
	}
	other := executor.WorkspaceResultRef{HeadCommit: "head-two"}
	gr := gate.GateResult{GateName: "fixture", Passed: true, Evidence: json.RawMessage(`{"value":1}`)}
	result := &gate.RunResult{Accepted: true, Results: []gate.GateResult{gr}}
	backend := &resumeEvidenceBackend{auditErr: errors.New("fixture audit refused")}
	runner := &WorkflowRunner{reporter: backend, completion: &workflowCompletion{}}
	lease := &executor.TaskLease{TaskID: "fixture"}
	record := func() error {
		return runner.recordWorkflowGateEvaluation(t.Context(), lease, "from", "to", gr.GateName, 0, result, snapshot)
	}
	if err := record(); err == nil || len(runner.completion.resultGateEvidence(&snapshot.ResultRef)) != 0 {
		t.Fatalf("unacknowledged evidence qualified: %v", err)
	}
	backend.auditErr = nil
	if err := record(); err != nil {
		t.Fatal(err)
	}
	if got := runner.completion.resultGateEvidence(&snapshot.ResultRef); len(got) != 1 || string(got[0].Evidence) != string(gr.Evidence) {
		t.Fatalf("acknowledged pass lost its evidence: %+v", got)
	}
	if got := runner.completion.resultGateEvidence(&other); len(got) != 0 {
		t.Fatalf("evidence moved to a different head: %+v", got)
	}
	runner.completion.clearGateEvidence(gr.GateName)
	result.Results[0].EvaluationSkipped = true
	if err := record(); err != nil || len(runner.completion.resultGateEvidence(&snapshot.ResultRef)) != 0 {
		t.Fatalf("an unevaluated replacement left qualifying evidence: %v", err)
	}
}
