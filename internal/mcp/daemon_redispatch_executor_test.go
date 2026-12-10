package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
)

// Local redispatch refuses an empty executor exactly as the cloud branch
// does, unless an executor is supplied. Before the fix the empty-executor check
// lived ONLY inside the cloud arm of redispatchEnqueuerAndContract, and execName
// was resolved AFTER beginSessionIfAvailable — so a local escalation whose
// metadata lacked `engine` enqueued a row with RequiredEngine "" (which the
// worker rejects as `engine "" not registered`), and a refusal, if it ever
// happened, would have opened an active-then-abandoned session row.

// redispatchExecutorTool builds the redispatch tool for the executor cases. The
// escalation's ExecutorName and Metadata are parameters so a test can present
// the metadata-less escalation the bug report describes; the enqueuer is the
// recording mock so the request body is observable.
func redispatchExecutorTool(t *testing.T, enqueuer *mockEnqueuer, beginner mcp.WorkSessionBeginner, executorName string, meta map[string]string) *mcp.DaemonTool {
	t.Helper()
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"simple-pipeline": processfixture.SimplePipelineProcessYAML,
	})
	procResolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}
	lifecycle := &escalatedLifecycle{
		mockLifecycle: mockLifecycle{processName: "simple-pipeline", status: "escalated"},
		escalated:     "escalated",
	}
	deps := mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: lifecycle}
	escProvider := &workflowEscalationProvider{escalation: &escalation.Escalation{
		ID: "resume-escalation", TaskID: "resume-task", ExecutorName: executorName,
		Metadata: meta,
	}}
	return newReceiptDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer: enqueuer, LocalEnqueuer: enqueuer, DispatchDeps: &deps,
		ConsumerLiveness: LiveTestConsumer(),
		ProjectRoot:      LiveTestProjectRoot(t),
		ProcessResolver:  procResolver, EscalationProvider: escProvider,
		WorkSessionBeginner: beginner,
		WorkflowStartStateResolver: &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
			StartState: "pending", Source: "initial", ProcessName: "simple-pipeline",
		}},
	})
}

// TestRedispatchRefused_EmptyExecutorNoMetadata is case (a): a local escalation
// whose metadata carries no `engine` and whose caller supplied no executor arg
// is refused with the exact cloud-arm message, before any durable state is
// written (no session, no reopen, no enqueue).
func TestRedispatchRefused_EmptyExecutorNoMetadata(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	beginner := &countingWorkSessionBeginner{}
	tool := redispatchExecutorTool(t, enqueuer, beginner, "", map[string]string{
		// The bug report's escalation metadata: no `engine` key.
		"gate_name": "code_review", "from_state": "gates", "to_state": "escalated",
	})
	res := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if !res.IsError {
		t.Fatalf("redispatch with no executor and no engine metadata returned success; want a refusal")
	}
	const want = "redispatch requires executor because the original executor was not captured in escalation metadata"
	if msg := daemonResultText(t, res); !strings.Contains(msg, want) {
		t.Errorf("refusal message = %q, want it to contain %q", msg, want)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("nothing must be enqueued on refusal; got %+v", enqueuer.lastReq)
	}
	if n := beginner.begins(); n != 0 {
		t.Errorf("BeginWorkSession calls = %d, want 0: the executor refusal must precede the session", n)
	}
	if n := beginner.abandoned(); n != 0 {
		t.Errorf("abandoned session rows = %d, want 0", n)
	}
}

// TestRedispatchUsesMetadataEngine is case (b): the engine recorded in the
// escalation metadata is put back on the lease, and the caller's model arg
// still becomes the contract model.
func TestRedispatchUsesMetadataEngine(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	beginner := &countingWorkSessionBeginner{}
	tool := redispatchExecutorTool(t, enqueuer, beginner, "", map[string]string{
		"engine": "codex", "model": "openrouter/deepseek/deepseek-v4.1-flash:nitro",
		"gate_name": "code_review",
	})
	res := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if res.IsError {
		t.Fatalf("redispatch with engine metadata was refused: %s", daemonResultText(t, res))
	}
	if enqueuer.lastReq.RequiredEngine != "codex" {
		t.Errorf("RequiredEngine = %q, want %q (metadata engine)", enqueuer.lastReq.RequiredEngine, "codex")
	}
	if enqueuer.lastReq.Contract.Model != "gpt-5" {
		t.Errorf("Contract.Model = %q, want the caller's model arg %q", enqueuer.lastReq.Contract.Model, "gpt-5")
	}
}

// TestRedispatchPreviousModelIsNeverTheEngine pins that previous_model reports
// only a recorded model: an escalation that recorded an engine but no model
// leaves previous_model empty instead of presenting the engine name as a model.
func TestRedispatchPreviousModelIsNeverTheEngine(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	beginner := &countingWorkSessionBeginner{}
	tool := redispatchExecutorTool(t, enqueuer, beginner, "", map[string]string{"engine": "codex"})
	res := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if res.IsError {
		t.Fatalf("redispatch with engine metadata was refused: %s", daemonResultText(t, res))
	}
	var out struct {
		Executor      string `json:"executor"`
		PreviousModel string `json:"previous_model"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, res)), &out); err != nil {
		t.Fatalf("redispatch result is not JSON: %v", err)
	}
	if out.Executor != "codex" {
		t.Errorf("executor = %q, want codex", out.Executor)
	}
	if out.PreviousModel != "" {
		t.Errorf("previous_model = %q, want empty: no model was recorded and an engine is not a model", out.PreviousModel)
	}
}

// TestRedispatchExplicitExecutorWins is case (c): an explicit executor argument
// outranks the metadata engine (the operator is deliberately re-targeting the
// attempt).
func TestRedispatchExplicitExecutorWins(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	beginner := &countingWorkSessionBeginner{}
	tool := redispatchExecutorTool(t, enqueuer, beginner, "", map[string]string{
		"engine": "codex",
	})
	res := callDaemonTool(t, tool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5", "executor": "test-exec",
	})
	if res.IsError {
		t.Fatalf("redispatch with an explicit executor was refused: %s", daemonResultText(t, res))
	}
	if enqueuer.lastReq.RequiredEngine != "test-exec" {
		t.Errorf("RequiredEngine = %q, want the explicit arg %q", enqueuer.lastReq.RequiredEngine, "test-exec")
	}
}
