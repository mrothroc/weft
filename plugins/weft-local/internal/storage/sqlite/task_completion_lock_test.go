package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type completionFixture struct {
	store     *SQLiteStore
	leaser    *SQLiteTaskLeaser
	old, want CompletionLock
	now       time.Time
}

func newCompletionFixture(t *testing.T, status string, g int64) completionFixture {
	t.Helper()
	s := newTestStore(t)
	task := seedReapTask(t, s, model.TaskStatusInProgress, status)
	now := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	old := CompletionLock{task, "holder", "queue-" + task, g, ""}
	want := CompletionLock{task, "successor", "new-row", 1, ""}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE tasks SET locked_by=? WHERE id=?`, []any{old.LockerID, task}},
		{`UPDATE task_queue SET lease_generation=?,lease_expires_at=?,leased_by=?,run_attempt=1 WHERE id=?`, []any{g, timefmt.Format(now.Add(-time.Hour)), old.LockerID, old.QueueID}},
		{`INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,lease_expires_at,admission_key,admission_digest,run_id,dispatched_at,placement,run_attempt) VALUES(?,?,'{"required_engine":"engine"}','leased',?,1,?,?,'fixture',?,?,'pool',1)`, []any{want.QueueID, task, want.LockerID, timefmt.Format(now.Add(time.Hour)), poolidentity.Key(), poolidentity.Admission().RunID, "2026-10-01T00:00:00.000000000Z"}},
		{`INSERT INTO task_completion_locks VALUES(?,?,?,?,?)`, []any{task, old.LockerID, old.QueueID, g, old.Root}},
	} {
		if _, err := s.DB().Exec(statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	l := NewSQLiteTaskLeaser(s.DB(), want.LockerID, []string{"codex", "engine"})
	if err := l.ConfigureLeaseClock(time.Hour, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	return completionFixture{s, l, old, want, now}
}
func (f completionFixture) reclaim(ctx context.Context) error {
	return f.store.WithTx(ctx, func(store storage.Store) error {
		q, err := completionSQL(store)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `UPDATE tasks SET locked_by=locked_by WHERE id=?`, f.want.TaskID); err != nil {
			return err
		}
		_, err = f.leaser.PrepareCompletionLock(ctx, store, f.want)
		return err
	})
}
func TestCompletionLockReclaimReservesRegrantHeadroom(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		g            int64
		refuse       bool
	}{
		{"expired_leased_max_minus_one", "leased", math.MaxInt64 - 1, true}, {"expired_leased_max", "leased", math.MaxInt64, true}, {"expired_leased_max_minus_two", "leased", math.MaxInt64 - 2, false}, {"terminal_completed_max_minus_one", "completed", math.MaxInt64 - 1, false}, {"terminal_failed_max_minus_one", "failed", math.MaxInt64 - 1, false}, {"terminal_max", "completed", math.MaxInt64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCompletionFixture(t, tc.status, tc.g)
			err := f.reclaim(t.Context())
			if tc.refuse && err == nil {
				t.Fatal("completion-lock reclaim consumed the last regrant generation")
			}
			if !tc.refuse && err != nil {
				t.Fatalf("terminal retained completion lock at MaxInt64-1 was stranded by regrant-only headroom refusal: %v", err)
			}
			var g int64
			var status string
			if err := f.store.DB().QueryRow(`SELECT lease_generation,status FROM task_queue WHERE id=?`, f.old.QueueID).Scan(&g, &status); err != nil {
				t.Fatal(err)
			}
			want := tc.g
			if !tc.refuse {
				want++
			}
			if g != want || status != tc.status {
				t.Fatal("generation fence stranded the expired queue row")
			}
			if tc.refuse {
				task, err := f.store.GetTask(t.Context(), f.old.TaskID)
				if err != nil || task.LockedBy != f.old.LockerID {
					t.Fatal("exhaustion changed holding lock")
				}
			} else {
				reason, err := f.leaser.CheckLeaseRef(t.Context(), executor.LeaseRef{Token: f.old.QueueID, Generation: fmt.Sprint(tc.g)})
				if err != nil || reason == "" {
					t.Fatal("old generation retained authority after fence")
				}
				if tc.status == "leased" {
					grant, err := f.leaser.LeaseTask(t.Context())
					if err != nil || grant.RowID != f.old.QueueID || grant.LeaseGeneration != fmt.Sprint(int64(math.MaxInt64)) {
						t.Fatalf("generation fence stranded the expired queue row: grant=%+v err=%v", grant, err)
					}
				}
			}
		})
	}
}
func TestCompletionLockRetirementComparesAcquisition(t *testing.T) {
	for _, field := range []string{"queue", "generation", "root", "locker"} {
		t.Run(field, func(t *testing.T) {
			f := newCompletionFixture(t, "leased", 1)
			wrong := f.old
			switch field {
			case "queue":
				wrong.QueueID = "foreign"
			case "generation":
				wrong.Generation++
			case "root":
				wrong.Root = "/foreign"
			case "locker":
				wrong.LockerID = "foreign"
			}
			if err := f.store.WithTx(t.Context(), func(store storage.Store) error { return RetireCompletionLock(t.Context(), store, wrong) }); err == nil {
				t.Fatal("record retirement removed successor holding acquisition")
			}
		})
	}
}
func TestCompletionLockReclaimFencesOldGeneration(t *testing.T) {
	f := newCompletionFixture(t, "leased", 1)
	oldLeaser := NewSQLiteTaskLeaser(f.store.DB(), f.old.LockerID, []string{"codex", "engine"})
	if err := oldLeaser.ConfigureLeaseClock(time.Hour, func() time.Time { return f.now.Add(-2 * time.Hour) }); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: f.old.QueueID, Generation: "1"}
	if reason, err := oldLeaser.CheckLeaseRef(t.Context(), ref); err != nil || reason != "" {
		t.Fatalf("pre-expiry old holder lacks positive authority: %s %v", reason, err)
	}
	if err := f.reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := oldLeaser.RenewLease(t.Context(), ref); err == nil {
		t.Fatal("delayed dead-holder renewal revived retired acquisition after different-row reclaim")
	}
}

func TestCompletionLockReapPreservesOriginalEffectCustody(t *testing.T) {
	f := newCompletionFixture(t, "leased", 1)
	ctx := t.Context()
	if _, err := f.store.DB().Exec(`UPDATE task_queue SET external_effect_recovery_state='evidence_required' WHERE id=?`, f.old.QueueID); err != nil {
		t.Fatal(err)
	}
	if err := f.reclaim(ctx); err != nil {
		t.Fatal(err)
	}
	setTaskStatusForTest(t, f.store, f.old.TaskID, model.TaskStatusCompleted)
	if next, err := f.leaser.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("reap admitted a replacement: %v", err)
	}
	var status, effect, reason string
	var current, original int64
	if err := f.store.DB().QueryRow(`SELECT status,external_effect_recovery_state,external_effect_recovery_reason,
		lease_generation,json_extract(external_effect_recovery_grant,'$.Generation')
		FROM task_queue WHERE id=?`, f.old.QueueID).Scan(&status, &effect, &reason, &current, &original); err != nil {
		t.Fatal(err)
	}
	if status != "leased" || effect != "held" || reason == "" || original != f.old.Generation || current != original+1 {
		t.Fatalf("reap custody = %s/%s reason=%q current=%d original=%d, want the original grant and one fence",
			status, effect, reason, current, original)
	}
}

func TestCompletionLockReclaimRetainsNewProcessDebt(t *testing.T) {
	for _, priorHold := range []bool{false, true} {
		t.Run(fmt.Sprintf("prior_hold_%t", priorHold), func(t *testing.T) {
			f := newCompletionFixture(t, "leased", 1)
			ctx := t.Context()
			if _, err := f.store.DB().Exec(`UPDATE task_queue SET external_effect_recovery_state='evidence_required',
				process_drain_hold_required=1 WHERE id=?`, f.old.QueueID); err != nil {
				t.Fatal(err)
			}
			if priorHold {
				if err := f.leaser.retireExpiredEffects(ctx, "1", nil); err != nil {
					t.Fatal(err)
				}
			}
			err := f.reclaim(ctx)
			if priorHold {
				if !errors.Is(err, model.ErrConflict) {
					t.Fatalf("existing process hold did not block reclaim: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("already-issued successor could not reclaim: %v", err)
			}
			holds, err := f.store.ListProcessHolds(ctx)
			if err != nil || len(holds) != 1 {
				t.Fatalf("reclaim did not preserve one process hold: count=%d err=%v", len(holds), err)
			}
			hold := holds[0]
			if hold.Lease.Token != f.old.QueueID || hold.Lease.Generation != "1" ||
				hold.RetirementGeneration != "2" || hold.MaterialState != "unknown" || hold.CapacityState != "held" {
				t.Fatalf("reclaim did not preserve exact original process debt: %+v", hold)
			}
			var original int64
			if err := f.store.DB().QueryRow(`SELECT json_extract(external_effect_recovery_grant,'$.Generation')
				FROM task_queue WHERE id=?`, f.old.QueueID).Scan(&original); err != nil || original != f.old.Generation {
				t.Fatalf("reclaim lost original effect custody: generation=%d err=%v", original, err)
			}
		})
	}
}

func TestCompletionLockSchemaCascadeKeepsQueueIndependent(t *testing.T) {
	f := newCompletionFixture(t, "leased", 1)
	if _, err := f.store.DB().Exec(`DELETE FROM task_queue WHERE id=?`, f.old.QueueID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM task_completion_locks WHERE task_id=?`, f.old.TaskID).Scan(&n); err != nil || n != 1 {
		t.Fatal("queue deletion silently discarded holding identity")
	}
	if _, err := f.store.DB().Exec(`DELETE FROM tasks WHERE id=?`, f.old.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM task_completion_locks WHERE task_id=?`, f.old.TaskID).Scan(&n); err != nil || n != 0 {
		t.Fatal("task deletion retained orphan completion lock")
	}
}

func TestRebindCompletionLockObserverRollback(t *testing.T) {
	f := newCompletionFixture(t, "leased", 1)
	ref := executor.LeaseRef{Token: f.want.QueueID, Generation: "1"}
	cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: f.want.TaskID, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "resume-observer", WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
	if err := NewSQLiteCheckpointStore(f.store.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := f.store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, ref.Token).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := f.leaser.ConfigureLeaseClock(2*time.Hour, func() time.Time { return f.now }); err != nil {
		t.Fatal(err)
	}
	observed := false
	_, _, err := f.leaser.rebindLease(t.Context(), ref, cp.ExecutionID, func(tx *sql.Tx, task string) error {
		observed = true
		if task != f.want.TaskID {
			t.Fatal("rebind observer saw wrong task")
		}
		var expiry string
		if err := tx.QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, ref.Token).Scan(&expiry); err != nil {
			return err
		}
		if expiry == before {
			t.Fatal("observer ran before renewal")
		}
		return errors.New("observer refused")
	})
	if err == nil || !observed {
		t.Fatal("observer rollback contract not exercised")
	}
	var after string
	if err := f.store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, ref.Token).Scan(&after); err != nil || after != before {
		t.Fatal("observer refusal committed renewal")
	}
	f.leaser.mu.Lock()
	_, active := f.leaser.activeRows[ref.Token]
	f.leaser.mu.Unlock()
	if active {
		t.Fatal("observer refusal published renewal")
	}
}

func TestReadCompletionLockScanFailureReturnsNil(t *testing.T) {
	s := newTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	record, err := readCompletionLock(t.Context(), s.DB(), "task")
	if err == nil {
		t.Fatal("closed database unexpectedly readable")
	}
	if record != nil {
		t.Fatal("completion lock Scan failure returned a non-nil record")
	}
}
