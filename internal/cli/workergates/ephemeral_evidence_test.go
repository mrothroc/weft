package workergates

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
)

type ephemeralEvidenceEngine struct{ root string }

func (e *ephemeralEvidenceEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.root = ws.RootDir
	return gate.StageOutput{Data: "engine artifact"}, nil
}

func TestEphemeralRuntimeCatalogEvidence(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	tr := &catalogTransport{response: &plugin.Response{Result: json.RawMessage(`{"passed":true,"gate_name":"check","violations":[]}`)}}
	engine := &ephemeralEvidenceEngine{}
	reporter := &dispositionReporter{}
	runtime := executor.NewRunnerRuntime(executor.TaskLease{
		TaskID: "ephemeral-evidence", LeaseToken: "token", TaskSpec: json.RawMessage(`{}`),
		Contract: executor.TaskContract{GateNames: []string{"check"}},
	}, executor.NewTmpdirProvisioner(), engine, catalogAdapter(t, tr, nil, false), reporter)
	if err := runtime.Run(t.Context()); err != nil {
		t.Fatalf("ephemeral runtime evidence was not recognised by catalog path: %v", err)
	}
	if len(tr.requests) != 1 {
		t.Fatalf("catalog requests=%d, want 1", len(tr.requests))
	}
	if reporter.completed != 1 || len(reporter.records) != 1 || !reporter.records[0].Passed {
		t.Fatalf("runtime did not complete with a passing catalog audit: %+v", reporter)
	}
	var params map[string]string
	if err := json.Unmarshal(tr.requests[0].Params, &params); err != nil {
		t.Fatal(err)
	}
	var evidence map[string]any
	if err := json.Unmarshal([]byte(params["evidence_json"]), &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence["root"] != engine.root || evidence["task_id"] != "ephemeral-evidence" || evidence["artifact"] != "engine artifact" || len(evidence) != 3 {
		t.Fatalf("catalog lost rooted artifact: %v", evidence)
	}
}
