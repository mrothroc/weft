package worker

import (
	"context"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
)

type frozenWorkflowBackend struct {
	*deliveryBackend
	stop          context.CancelFunc
	patch         []byte
	received      string
	receivedPatch string
}

func (b *frozenWorkflowBackend) EnterWorkflowState(_ context.Context, _, _, state string) error {
	if state == "checked" {
		b.lease.TaskSpec[5] = '2'
		b.patch[0] = 'x'
		b.stop()
	}
	return nil
}
func (b *frozenWorkflowBackend) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	b.reports.Add(1)
	b.received = string(event.TaskSpec)
	if event.Dehydration != nil {
		b.receivedPatch = string(event.Dehydration.WorkspacePatch)
	}
	return nil
}
func TestWorkflowHandlerReportsFrozenOutcome(t *testing.T) {
	w, b := deliveryLoop(t, true, false)
	b.lease.TaskSpec = []byte(`{"a":1}`)
	b.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, escalation_handler: pause}\n - {name: finished, terminal: true, terminal_kind: success}", 1)
	patch := []byte("original patch")
	w.workflowRunner.SetDehydrator(&mockDehydrator{payload: &executor.DehydrationPayload{WorkspacePatch: patch}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	source := &frozenWorkflowBackend{deliveryBackend: b, stop: cancel, patch: patch}
	w.reporter = source
	if err := w.Run(ctx); err != nil {
		t.Errorf("workflow handler frozen outcome Run error: %v", err)
	}
	if source.received != `{"a":1}` || source.receivedPatch != "original patch" || b.reports.Load() != 1 {
		t.Errorf("workflow handler did not submit frozen outcome: spec=%s patch=%s reports=%d", source.received, source.receivedPatch, b.reports.Load())
	}
}
