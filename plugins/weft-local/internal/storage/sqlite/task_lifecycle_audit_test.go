package sqlite

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	nativeSQLite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type auditLifecyclePatch struct {
	sqliteTaskLifecycleUpdate
	audit storage.TaskLifecycleAudit
}

func (p auditLifecyclePatch) LifecycleAudit() storage.TaskLifecycleAudit { return p.audit }

type interleavedAuditLifecyclePatch struct {
	auditLifecyclePatch
	beforeWrite func()
}

func (p interleavedAuditLifecyclePatch) ExpectedUpdatedAt() *time.Time {
	p.beforeWrite()
	return p.auditLifecyclePatch.ExpectedUpdatedAt()
}

func TestAuditedLifecycleConcurrentWriter(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "before concurrent write"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "cancel with audit"})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreign.Close() })
	conn, err := foreign.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// A writer reservation must make the competing write return immediately.
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	writeProject := func() error {
		// The autocommit write changes the WAL without touching the task's version.
		_, err := conn.ExecContext(ctx, "UPDATE projects SET name=? WHERE id=?", "after concurrent write", project.ID)
		return err
	}
	startWrite := make(chan struct{})
	stop := make(chan struct{})
	defer close(stop)
	writeResult := make(chan error)
	go func() {
		select {
		case <-startWrite:
			writeResult <- writeProject()
		case <-stop:
		}
	}()

	status, reason, actor := model.TaskStatusCancelled, "cancelled by test", "test-actor"
	var recorded, attempted bool
	var foreignErr error
	got, updateErr := s.UpdateTaskLifecycleWithAudit(ctx, before.ID, interleavedAuditLifecyclePatch{
		auditLifecyclePatch: auditLifecyclePatch{
			sqliteTaskLifecycleUpdate: sqliteTaskLifecycleUpdate{status: &status, expectedUpdatedAt: &before.UpdatedAt},
			audit:                     storage.TaskLifecycleAudit{WriteStatusHistory: true, ChangedBy: actor, ChangeReason: &reason, StatusHistoryRecorded: &recorded},
		},
		// SQLite reads the task for the audit before it extracts this patch field.
		beforeWrite: sync.OnceFunc(func() {
			attempted = true
			close(startWrite)
			foreignErr = <-writeResult
		}),
	})
	if !attempted {
		t.Fatalf("audited update did not reach the write barrier: %v", updateErr)
	}
	if foreignErr != nil {
		var nativeErr *nativeSQLite.Error
		if !errors.As(foreignErr, &nativeErr) || nativeErr.Code() != sqlite3.SQLITE_BUSY {
			t.Fatalf("competing write: %v", foreignErr)
		}
	}
	if updateErr != nil {
		t.Fatalf("audited update: %v (competing write error: %v)", updateErr, foreignErr)
	}
	if foreignErr != nil {
		if err := writeProject(); err != nil {
			t.Fatalf("competing write after audited commit: %v", err)
		}
	}
	if got == nil || got.Status != status || !recorded {
		t.Fatalf("audited update returned task=%+v, history recorded=%t", got, recorded)
	}
}

func TestAuditedLifecycleTransaction(t *testing.T) {
	for _, mode := range []string{"healthy", "insert_failure", "occ_conflict", "missing_actor"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := newTestStore(t)
			project, err := s.CreateProject(ctx, model.CreateProject{Name: "atomic history"})
			if err != nil {
				t.Fatal(err)
			}
			before, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "audit"})
			if err != nil {
				t.Fatal(err)
			}
			before = enterCheckedSQLiteWork(t, s, before)
			historyBefore, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: before.ID})
			if err != nil {
				t.Fatal(err)
			}
			status, reason, actor := model.TaskStatusCompleted, "52 bytes are not required; nonempty is", "test-actor"
			now, expected := time.Now(), before.UpdatedAt
			completedAt := &now
			empty := ""
			var cleared *time.Time
			recorded := true // failure must clear an old receipt
			if mode == "insert_failure" {
				if _, err := s.DB().ExecContext(ctx, `CREATE TRIGGER reject_audit BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(FAIL, 'audit insert rejected'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "occ_conflict" {
				expected = expected.Add(-time.Second)
			}
			if mode == "missing_actor" {
				actor = ""
			}
			got, writeErr := s.UpdateTaskLifecycleWithAudit(ctx, before.ID, auditLifecyclePatch{
				sqliteTaskLifecycleUpdate: sqliteTaskLifecycleUpdate{status: &status, completedAt: &completedAt, claimedBy: &empty, claimedAt: &cleared, expectedUpdatedAt: &expected},
				audit:                     storage.TaskLifecycleAudit{WriteStatusHistory: true, ChangedBy: actor, ChangeReason: &reason, StatusHistoryRecorded: &recorded},
			})
			after, err := s.GetTask(ctx, before.ID)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: before.ID})
			if err != nil {
				t.Fatal(err)
			}
			if mode != "healthy" {
				if writeErr == nil || got != nil || recorded || after.Status != before.Status || after.CompletedAt != nil || !after.UpdatedAt.Equal(before.UpdatedAt) || len(rows) != len(historyBefore) {
					t.Fatalf("failed audit transaction leaked state: err=%v receipt=%t task=%+v rows=%+v", writeErr, recorded, after, rows)
				}
				if mode == "insert_failure" && !strings.Contains(writeErr.Error(), "audit insert rejected") {
					t.Fatalf("wrong injected error: %v", writeErr)
				}
				if mode == "occ_conflict" && !errors.Is(writeErr, model.ErrConflict) {
					t.Fatalf("wrong OCC error: %v", writeErr)
				}
				return
			}
			if len(rows) != len(historyBefore)+1 {
				t.Fatalf("expected a single new completion audit, rows=%+v", rows)
			}
			rows = rows[len(historyBefore):]
			if writeErr != nil || got == nil || !recorded || after.Status != status || len(rows) != 1 || rows[0].Reason != reason || rows[0].ChangedBy != actor || rows[0].FromStatus != string(before.Status) {
				t.Fatalf("healthy audited transaction lost data: err=%v receipt=%t rows=%+v", writeErr, recorded, rows)
			}
			t.Logf("sent_bytes=%d read_bytes=%d receipt=%t", len(reason), len(rows[0].Reason), recorded)
		})
	}
}
