package event

import (
	"context"
	"testing"
	"wefthq.dev/weft/internal/executor"
)

func TestProgressFailureSuppressesOnlyDuplicateReport(t *testing.T) {
	for _, suppressed := range []bool{false, true} {
		updates := &mockTaskUpdater{}
		sessions := &mockSessionTracker{}
		costs := &mockCostRecorder{}
		p := NewProcessor(updates, sessions, &mockEscalationCreator{})
		p.SetCostRecorder(costs)
		p.handleFailed(context.Background(), executor.FailedEvent{TaskID: "item", Reason: "PROGRESS_REPORT_REFUSED", SuppressFailureReport: suppressed, Usage: &executor.TokenUsage{}})
		want := 1
		if suppressed {
			want = 0
		}
		if len(updates.getCalls()) != want || len(sessions.getCalls()) != 1 || len(costs.getCalls()) != 1 {
			t.Fatalf("suppression affected report/session/cost: %v %v %v", updates.getCalls(), sessions.getCalls(), costs.getCalls())
		}
	}
}
