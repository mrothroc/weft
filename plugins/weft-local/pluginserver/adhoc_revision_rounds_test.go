package pluginserver

import (
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestRevisionRoundsAdhocInbox(t *testing.T) {
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	event := executor.EscalationEvent{
		TaskID: f.task, Reason: "STAGE_REVISION_ROUND_LIMIT", Question: "Artifact draft@r3, round 3. Address the open finding?",
		Metadata: map[string]string{"worktree_path": f.root, "round_count": "3", "artifact_findings": `[{"message":"open finding","severity":"HIGH"}]`},
	}
	request, err := f.adapter.Request("escalate", daemonproto.TaskAdhocCommand{Message: event.Reason, Event: &event})
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), f.adapter.Grant.Binding())
	if receipt, err := f.adapter.Execute(ctx, request); err != nil || receipt.Event == nil {
		t.Fatalf("signed escalation: %+v %v", receipt, err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := plugin.PendingEscalations(ctx, f.task)
	if err != nil || len(rows) != 1 || rows[0].Question != event.Question || rows[0].Metadata["artifact_findings"] != event.Metadata["artifact_findings"] {
		t.Fatalf("inbox lost escalation: %+v %v", rows, err)
	}
	task, err := f.store.GetTask(ctx, f.task)
	if err != nil || task.Status != "escalated" || task.ClaimedBy != "" {
		t.Fatalf("task did not park: %+v %v", task, err)
	}
}
