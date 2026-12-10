package scheduler

import (
	"context"
	"testing"
	"wefthq.dev/weft/core/executor"
)

type tokenStateUpdater struct {
	mockTaskUpdater
	entered string
}

func (u *tokenStateUpdater) EnterWorkflowState(_ context.Context, id, _, _ string) error {
	u.entered = id
	return nil
}
func TestLocalTaskSourceTaskTokenCharacterization(t *testing.T) {
	const id = "task-id-convention"
	ctx := context.Background()
	claimer := &mockClaimer{}
	u := &tokenStateUpdater{}
	esc := &mockEscalationCreator{}
	pub := &mockPublisher{}
	s := NewLocalTaskSource(claimer, u, esc)
	s.SetEventPublisher(pub)
	if err := s.Progress(ctx, id, 50, "note"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnterWorkflowState(ctx, id, "from", "to"); err != nil {
		t.Fatal(err)
	}
	if err := s.Complete(ctx, id, executor.RunResult{Success: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Fail(ctx, id, "failed"); err != nil {
		t.Fatal(err)
	}
	if err := s.Escalate(ctx, id, executor.EscalationEvent{Reason: "review"}); err != nil {
		t.Fatal(err)
	}
	if u.logProgressCalls[0].taskID != id || u.entered != id || u.completeCalls[0].taskID != id || u.failCalls[0].taskID != id || u.pauseCalls[0] != id || claimer.releasedID != id || esc.calls[0].taskID != id {
		t.Fatal("shared task-ID translation convention changed")
	}
	if len(pub.events) != 3 {
		t.Fatalf("terminal events=%d", len(pub.events))
	}
	for _, evt := range pub.events {
		if evt.TaskID != id {
			t.Fatalf("published task ID=%q want %q", evt.TaskID, id)
		}
	}
}
