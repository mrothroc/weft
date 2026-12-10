package sharedtasks_test

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

type auditResolutionSink struct{ row shared.Resolution }

func (s *auditResolutionSink) GetEscalation(context.Context, string) (*shared.Resolution, error) {
	return &s.row, nil
}
func (s *auditResolutionSink) ResolveEscalation(_ context.Context, _, answer, by string) (*shared.Resolution, error) {
	s.row.Status, s.row.Answer, s.row.ResolvedBy = "resolved", answer, by
	return &s.row, nil
}

func TestEscalationReopenAuditAtomicity(t *testing.T) {
	for _, failHistory := range []bool{false, true} {
		name := "healthy"
		if failHistory {
			name = "history_insert_fails"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			svc, store := newTestServiceForAdapter(t)
			task := seedClaimableTask(t, svc, store)
			if _, err := svc.Claim(ctx, task.ID, "actor"); err != nil {
				t.Fatal(err)
			}
			enterAdapterCheckedWork(t, svc, task.ID)
			before, err := svc.Complete(ctx, task.ID, "actor", "original completion")
			if err != nil {
				t.Fatal(err)
			}
			if failHistory {
				if _, err := store.DB().ExecContext(ctx, `CREATE TRIGGER fail_reopen_audit BEFORE INSERT ON task_status_log WHEN NEW.to_status = 'in_progress' BEGIN SELECT RAISE(FAIL, 'reopen history rejected'); END`); err != nil {
					t.Fatal(err)
				}
			}
			h := sharedtasks.New(fromCollaborators(svc.SharedHandlerCollaborators()))
			sink := &auditResolutionSink{row: shared.Resolution{ID: "escalation", TaskID: task.ID, Status: "pending"}}
			h.Escalations = sink
			got, err := h.ResolveEscalation(ctx, "escalation", "resume with evidence", shared.Actor{AgentID: "resolver"})
			if err != nil || got == nil || sink.row.Status != "resolved" {
				t.Fatalf("resolution contract: %v %v", got, err)
			}
			after, err := store.GetTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
			if err != nil {
				t.Fatal(err)
			}
			var reasons []string
			for _, row := range rows {
				if row.ToStatus == "in_progress" && row.FromStatus == "completed" {
					if row.ChangedBy != "resolver" {
						t.Fatalf("wrong reopen attribution: %+v", row)
					}
					reasons = append(reasons, row.Reason)
				}
			}
			if failHistory {
				if got.ReopenError == nil || !strings.Contains(got.ReopenError.Error(), "reopen history rejected") || got.Task != nil || after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) || after.CompletedAt == nil || len(reasons) != 0 {
					t.Fatalf("failed reopen did not roll back task/history: result=%+v after=%+v rows=%v", got, after, reasons)
				}
				return
			}
			if got.ReopenError != nil || after.Status != "in_progress" || after.ClaimedBy != "resolver" || after.CompletedAt != nil || len(reasons) != 1 || reasons[0] != "escalation resolved" {
				t.Fatalf("healthy reopen missing history/lifecycle: result=%+v task=%+v reasons=%v", got, after, reasons)
			}
			t.Logf("reopen reason sent_bytes=%d read_bytes=%d", len("escalation resolved"), len(reasons[0]))
		})
	}
}
