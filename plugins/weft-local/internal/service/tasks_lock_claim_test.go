package service

import (
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestCompletionLockClaimHandoffRollback(t *testing.T) {
	for _, arm := range []string{"ordinary", "same", "unrelated", "audit_failure"} {
		t.Run(arm, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "handoff"})
			if err != nil {
				t.Fatal(err)
			}
			holder := "old"
			if arm == "unrelated" {
				holder = "human"
			}
			seedRedispatchReservation(t, svc, task.ID, holder)
			if arm == "audit_failure" {
				if _, err := store.DB().Exec(`CREATE TRIGGER refuse_handoff_audit BEFORE INSERT ON work_logs BEGIN SELECT RAISE(ABORT,'audit refused'); END`); err != nil {
					t.Fatal(err)
				}
			}
			next := "new"
			if arm == "same" {
				next = "old"
			}
			before, err := store.GetTask(t.Context(), task.ID)
			if err != nil {
				t.Fatal(err)
			}
			err = store.WithTx(t.Context(), func(tx storage.Store) error {
				return svc.InTransaction(tx).ReclaimCompletionLockClaim(t.Context(), task.ID, "old", next)
			})
			if arm == "audit_failure" {
				if err == nil {
					t.Fatal("completion lock handoff accepted missing mandatory audit")
				}
				after, readErr := store.GetTask(t.Context(), task.ID)
				if readErr != nil || after.ClaimedBy != before.ClaimedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
					t.Fatal("failed handoff audit changed claim")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			after, err := store.GetTask(t.Context(), task.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := holder
			if arm == "ordinary" {
				want = next
			}
			if after.ClaimedBy != want || after.Status != before.Status {
				t.Fatal("completion-lock claim handoff changed unrelated ownership or status")
			}
		})
	}
}
