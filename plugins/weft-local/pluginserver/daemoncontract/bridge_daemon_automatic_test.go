package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// The synthetic process has no task lifecycle mapping. Use the real
// task claim and recorder, isolating unrelated state and progress reporting.
type automaticSource struct{ *workflowStateSource }

func (*automaticSource) EnterWorkflowState(context.Context, string, string, string) error { return nil }
func (*automaticSource) Complete(context.Context, string, executor.RunResult) error       { return nil }

func (*automaticSource) Progress(context.Context, string, int, string) error { return nil }

func TestWorkerAutomaticGatePublicRead(t *testing.T) {
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "claim", map[string]any{"task_id": id, "agent_id": servertest.WorkerID}))
	source := &workflowStateSource{h: h}
	ref := executor.LeaseRef{Token: "fixture", Generation: "1"}
	lease := &executor.TaskLease{TaskID: id, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RequiredEngine: "claude", LeaseTimeout: time.Minute, TaskSpec: json.RawMessage(`{}`), Run: executor.RunBinding{RunID: uuid.NewString(), Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref}}
	lease.Workflow = &executor.WorkflowSpec{ProcessYAML: `process: {name: automatic}
initial: inspect
states: [{name: inspect}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: inspect, to: [done]}]
gates: {zeta: {}, alpha: {}}
gate_bindings:
 - {transition: {from: inspect, to: done}, gate: zeta, auto: true}
 - {transition: {from: inspect, to: done}, gate: alpha, auto: true}
`}
	runner := worker.NewWorkflowRunner(&automaticSource{source}, func(string) (executor.RuntimeEngine, error) { return &progressTestEngine{}, nil }, progressTestWorkspace{h.Root}, progressTestGates{})
	if err := runner.RunWorkflow(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	rows := readFlatVerdicts(t, h, lease.TaskID)
	if len(rows) != 2 || rows[0].EvaluationID == rows[1].EvaluationID || rows[0].ProgressID == rows[1].ProgressID {
		t.Fatalf("rows %+v", rows)
	}
	for i, name := range []string{"zeta", "alpha"} {
		r := rows[i]
		if r.GateName != name || r.TaskID != lease.TaskID || r.FromState != "inspect" || r.ToState != "done" || r.Attempt != 1 || !r.Passed || r.ProgressID == "" || r.EvaluationID == "" {
			t.Fatalf("row %d: %+v", i, r)
		}
	}
}
