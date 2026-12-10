package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func sessionTask(t *testing.T, s *SQLiteStore) *model.Task {
	t.Helper()
	p, err := s.CreateProject(context.Background(), model.CreateProject{Name: "session project"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(context.Background(), model.CreateTask{ProjectID: p.ID, Title: "session task"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}
func sessionBegin(t *testing.T, s *SQLiteStore, id, source string) *model.WorkSession {
	t.Helper()
	ws, err := s.BeginWorkSession(context.Background(), model.BeginWorkSession{TaskID: id, AgentID: source, RepoRoot: s.projectRoot, ExecutionSource: source, BaselineGitSHA: "baseline", Metadata: map[string]string{"lineage": "keep"}})
	if err != nil {
		t.Fatal(err)
	}
	return ws
}
func enterCheckedSQLiteWork(t *testing.T, s *SQLiteStore, task *model.Task) *model.Task {
	t.Helper()
	ctx := t.Context()
	if task.ClaimedBy == "" {
		var err error
		task, err = s.ClaimTaskLifecycle(ctx, task.ID, "owner", &task.UpdatedAt)
		if err != nil {
			t.Fatal(err)
		}
	}
	row, err := s.UpdateTaskLifecycle(ctx, task.ID, sessionPatch(task, model.TaskStatusInProgress))
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func sessionPatch(task *model.Task, status model.TaskStatus) sqliteTaskLifecycleUpdate {
	var completed *time.Time
	if status == model.TaskStatusCompleted {
		now := time.Now()
		completed = &now
	}
	patch := sqliteTaskLifecycleUpdate{status: &status, completedAt: &completed, expectedUpdatedAt: &task.UpdatedAt}
	if status == model.TaskStatusCompleted {
		empty := ""
		var noClaim *time.Time
		patch.claimedBy = &empty
		patch.claimedAt = &noClaim
	}
	return patch
}
func TestWorkSessionTerminalLifecycleClosesAtomically(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusBlocked, model.TaskStatusEscalated, model.TaskStatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			if status == model.TaskStatusCompleted {
				task = enterCheckedSQLiteWork(t, s, task)
			}
			ws := sessionBegin(t, s, task.ID, "daemon.enqueue")
			if _, err := s.UpdateTaskLifecycle(context.Background(), task.ID, sessionPatch(task, status)); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetWorkSession(context.Background(), ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := model.WorkSessionStatusEnded
			if status == model.TaskStatusCancelled {
				want = model.WorkSessionStatusCancelled
			}
			if got.Status != want || got.EndedAt == nil || got.Metadata["terminal_reason"] != "task_"+string(status) || got.Metadata["lineage"] != "keep" || got.BaselineGitSHA != "baseline" {
				t.Fatalf("terminal task retains active work session: %+v", got)
			}
		})
	}
}
func TestWorkSessionFinalizationRollback(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	ws := sessionBegin(t, s, task.ID, "daemon.enqueue")
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_session_end BEFORE UPDATE OF status ON work_sessions WHEN NEW.status <> 'active' BEGIN SELECT RAISE(ABORT,'session closure refused'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := s.UpdateTaskLifecycle(context.Background(), task.ID, sessionPatch(task, model.TaskStatusBlocked))
	got, getErr := s.GetTask(context.Background(), task.ID)
	if getErr != nil {
		t.Fatal(getErr)
	}
	current, getErr := s.GetWorkSession(context.Background(), ws.ID)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if err == nil || got.Status != task.Status || !got.UpdatedAt.Equal(task.UpdatedAt) || current.Status != model.WorkSessionStatusActive {
		t.Fatalf("task lifecycle committed despite session closure refusal: err=%v task=%+v session=%+v", err, got, current)
	}
}
func TestWorkSessionDispatchTerminalOrdering(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	port, ok := any(s).(interface {
		BeginDispatchWorkSession(context.Context, model.BeginWorkSession) (*model.WorkSession, bool, error)
	})
	if !ok {
		t.Fatal("dispatch did not reach atomic session begin")
	}
	p := model.BeginWorkSession{TaskID: task.ID, AgentID: "dispatcher", RepoRoot: s.projectRoot, ExecutionSource: "daemon.enqueue"}
	first, _, err := port.BeginDispatchWorkSession(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	task, err = s.UpdateTaskLifecycle(context.Background(), task.ID, sessionPatch(task, model.TaskStatusBlocked))
	if err != nil {
		t.Fatal(err)
	}
	closed, err := s.GetWorkSession(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if closed.Status != model.WorkSessionStatusEnded {
		t.Fatal("terminal task retains active work session")
	}
	fresh, _, err := port.BeginDispatchWorkSession(context.Background(), p)
	if err != nil {
		t.Fatalf("managed begin refused from task status: %v", err)
	}
	if fresh.ID == first.ID || fresh.Status != model.WorkSessionStatusActive {
		t.Fatal("fresh attempt was closed from old task status")
	}
	assigned := "someone"
	task, err = s.UpdateTaskLifecycle(context.Background(), task.ID, sqliteTaskLifecycleUpdate{assignedTo: &assigned, expectedUpdatedAt: &task.UpdatedAt})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err = s.GetWorkSession(context.Background(), fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != model.WorkSessionStatusActive {
		t.Fatal("status-free patch closed current attempt")
	}
	if _, err = s.UpdateTaskLifecycle(context.Background(), task.ID, sessionPatch(task, model.TaskStatusBlocked)); err != nil {
		t.Fatal(err)
	}
	fresh, err = s.GetWorkSession(context.Background(), fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != model.WorkSessionStatusEnded {
		t.Fatal("next terminal write retained active attempt")
	}
	stale := sessionPatch(task, model.TaskStatusCompleted)
	if _, err = s.UpdateTaskLifecycle(context.Background(), task.ID, stale); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale OCC accepted: %v", err)
	}
}

func TestWorkSessionDispatchBeginAtomic(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	second, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	})
	p := model.BeginWorkSession{TaskID: task.ID, AgentID: "enqueue", RepoRoot: s.projectRoot, ExecutionSource: "daemon.enqueue"}
	first, _, err := s.BeginDispatchWorkSession(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	p.AgentID = "worker"
	p.ExecutionSource = "daemon.worker"
	p.Metadata = map[string]string{"lease_execution_id": "forged", "executor": "engine"}
	handoff, yes, err := s.BeginDispatchWorkSession(context.Background(), p)
	if err != nil || !yes || handoff.ID != first.ID || handoff.Metadata["lease_execution_id"] != "" || handoff.AgentID != first.AgentID {
		t.Fatalf("handoff lost lineage or inherited authority: %+v resumed=%v err=%v", handoff, yes, err)
	}
	p.ExecutionSource = "daemon.redispatch"
	p.Metadata = map[string]string{"escalation_id": "next", "lease_execution_id": "forged", "terminal_reason": "old"}
	start := make(chan struct{})
	results := make(chan *model.WorkSession, 2)
	errs := make(chan error, 2)
	for _, db := range []*SQLiteStore{s, second} {
		go func(db *SQLiteStore) {
			<-start
			ws, _, err := db.BeginDispatchWorkSession(context.Background(), p)
			results <- ws
			errs <- err
		}(db)
	}
	close(start)
	var ids []string
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		ws := <-results
		if ws == nil {
			t.Fatal("atomic begin returned nil")
		}
		ids = append(ids, ws.ID)
		if ws.Metadata["lease_execution_id"] != "" || ws.Metadata["terminal_reason"] != "" {
			t.Fatal("replacement inherited predecessor authority")
		}
	}
	if ids[0] != ids[1] {
		t.Fatal("same escalation changed session ID")
	}
	old, err := s.GetWorkSession(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != model.WorkSessionStatusAbandoned || old.Metadata["terminal_reason"] != "superseded" {
		t.Fatal("superseded session remains active")
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM work_sessions WHERE task_id=? AND repo_root=? AND status='active'`, task.ID, s.projectRoot).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("duplicate active task session")
	}
	p.Metadata["escalation_id"] = "different"
	next, _, err := s.BeginDispatchWorkSession(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if next.ID == ids[0] {
		t.Fatal("redispatch reused predecessor session")
	}
	p.RepoRoot = "/another-root"
	other, _, err := s.BeginDispatchWorkSession(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	next, err = s.GetWorkSession(context.Background(), next.ID)
	if err != nil {
		t.Fatal(err)
	}
	if next.Status != model.WorkSessionStatusActive || other.ID == next.ID {
		t.Fatal("root separation lost")
	}
}
func TestWorkSessionDispatchInsertRollback(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	ws := sessionBegin(t, s, task.ID, "daemon.enqueue")
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_replacement BEFORE INSERT ON work_sessions BEGIN SELECT RAISE(ABORT,'replacement refused'); END`); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.BeginDispatchWorkSession(context.Background(), model.BeginWorkSession{TaskID: task.ID, AgentID: "new", RepoRoot: s.projectRoot, ExecutionSource: "daemon.redispatch"})
	got, getErr := s.GetWorkSession(context.Background(), ws.ID)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if err == nil || got.Status != model.WorkSessionStatusActive || !got.UpdatedAt.Equal(ws.UpdatedAt) {
		t.Fatal("prior session changed after replacement insert failed")
	}
}
func TestWorkSessionDispatchBeginPreservesStatusHint(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusBlocked, model.TaskStatusCancelled, model.TaskStatusEscalated} {
		t.Run(string(status), func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			if status == model.TaskStatusCompleted {
				task = enterCheckedSQLiteWork(t, s, task)
			}
			var err error
			task, err = s.UpdateTaskLifecycle(context.Background(), task.ID, sessionPatch(task, status))
			if err != nil {
				t.Fatal(err)
			}
			for _, source := range []string{"daemon.enqueue", "daemon.worker", "daemon.redispatch"} {
				_, _, err := s.BeginDispatchWorkSession(context.Background(), model.BeginWorkSession{TaskID: task.ID, AgentID: "operator", RepoRoot: s.projectRoot, ExecutionSource: source})
				if err != nil {
					t.Fatalf("managed begin refused from task status: %v", err)
				}
			}
		})
	}
}
func TestWorkSessionAuditedClosureRollbackAndPagination(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	for range 105 {
		sessionBegin(t, s, task.ID, "daemon.enqueue")
	}
	status, reason := model.TaskStatusBlocked, "block"
	patch := auditLifecyclePatch{sqliteTaskLifecycleUpdate: sessionPatch(task, status), audit: storage.TaskLifecycleAudit{WriteStatusHistory: true, ChangedBy: "operator", ChangeReason: &reason}}
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_audited_close BEFORE UPDATE OF status ON work_sessions BEGIN SELECT RAISE(ABORT,'closure refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTaskLifecycleWithAudit(context.Background(), task.ID, patch); err == nil {
		t.Fatal("audited lifecycle committed despite session closure refusal")
	}
	got, err := s.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != task.Status {
		t.Fatal("audited task escaped rollback")
	}
	history, err := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 0 {
		t.Fatal("audit escaped rollback")
	}
	if _, err := s.db.Exec(`DROP TRIGGER refuse_audited_close`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTaskLifecycleWithAudit(context.Background(), task.ID, patch); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM work_sessions WHERE task_id=? AND status='active'`, task.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("terminal task retains active work session beyond first page")
	}
}

// sessionTrace observes the real driver's boundary without production hooks.
type sessionTrace struct {
	mu         sync.Mutex
	statements []string
	unbounded  bool
}

func (trace *sessionTrace) record(ctx context.Context, query string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.statements = append(trace.statements, query)
	if _, ok := ctx.Deadline(); !ok {
		trace.unbounded = true
	}
}

type sessionTraceDriver struct {
	native driver.Driver
	trace  *sessionTrace
}

func (d sessionTraceDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.native.Open(name)
	if err != nil {
		return nil, err
	}
	return sessionTraceConn{Conn: conn, trace: d.trace}, nil
}

type sessionTraceConn struct {
	driver.Conn
	trace *sessionTrace
}

func (c sessionTraceConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.trace.record(ctx, query)
	exec, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return exec.ExecContext(ctx, query, args)
}
func (c sessionTraceConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.trace.record(ctx, query)
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return queryer.QueryContext(ctx, query, args)
}
func observedSessionStore(t *testing.T, s *SQLiteStore) (*SQLiteStore, *sessionTrace) {
	t.Helper()
	trace := &sessionTrace{}
	id, err := model.GenerateID()
	if err != nil {
		t.Fatal(err)
	}
	name := "session-trace-" + id
	sql.Register(name, sessionTraceDriver{native: s.db.Driver(), trace: trace})
	db, err := sql.Open(name, s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return &SQLiteStore{db: db, dbPath: s.dbPath, projectRoot: s.projectRoot}, trace
}
func TestWorkSessionDispatchWriteBeforeRead(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	observed, trace := observedSessionStore(t, s)
	_, _, err := observed.BeginDispatchWorkSession(context.Background(), model.BeginWorkSession{TaskID: task.ID, RepoRoot: s.projectRoot, AgentID: "operator", ExecutionSource: "daemon.enqueue"})
	if err != nil {
		t.Fatal(err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if len(trace.statements) == 0 || !strings.HasPrefix(trace.statements[0], "UPDATE work_sessions") {
		t.Fatalf("dispatch transaction read before writer lock: %v", trace.statements)
	}
}

func TestWorkSessionFinalizationUsesCallerTransaction(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	ws := sessionBegin(t, s, task.ID, "daemon.enqueue")
	err := s.WithTx(context.Background(), func(tx storage.Store) error {
		if _, err := tx.UpdateTaskLifecycle(context.Background(), task.ID, sessionPatch(task, model.TaskStatusBlocked)); err != nil {
			t.Fatalf("session finalization opened a nested transaction: %v", err)
		}
		inside, err := tx.GetWorkSession(context.Background(), ws.ID)
		if err != nil {
			return err
		}
		if inside.Status != model.WorkSessionStatusEnded {
			t.Fatal("closure escaped caller transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetWorkSession(context.Background(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.WorkSessionStatusEnded {
		t.Fatal("caller commit lost closure")
	}
}
func TestWorkSessionFinalizationPreservesLeaseLossHistory(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	ctx := context.Background()
	var histories []*model.WorkSession
	for _, status := range []model.WorkSessionStatus{model.WorkSessionStatusRevoked, model.WorkSessionStatusCancelled} {
		ws := sessionBegin(t, s, task.ID, "daemon.enqueue")
		ended, err := s.EndWorkSession(ctx, ws.ID, model.EndWorkSession{Status: status, Metadata: map[string]string{"lease_loss_reason": "owner_mismatch", "lease_loss_observed_at": formatTime(time.Now()), "terminal_reason": string(status)}})
		if err != nil {
			t.Fatal(err)
		}
		histories = append(histories, ended)
	}
	active := sessionBegin(t, s, task.ID, "daemon.enqueue")
	if _, err := s.UpdateTaskLifecycle(ctx, task.ID, sessionPatch(task, model.TaskStatusBlocked)); err != nil {
		t.Fatalf("terminal finalization rejected settled loss history: %v", err)
	}
	for _, history := range histories {
		got, err := s.GetWorkSession(ctx, history.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(history, got) {
			t.Fatal("terminal finalization rewrote lease-loss history")
		}
	}
	got, err := s.GetWorkSession(ctx, active.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.WorkSessionStatusEnded {
		t.Fatal("active sibling did not close")
	}
}
func TestWorkSessionFinalizationCallerRollback(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprint(after), func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			ws := sessionBegin(t, s, task.ID, "daemon.enqueue")
			ctx := context.Background()
			refusal := &executor.LeaseLostError{Loss: executor.LeaseLoss{TaskID: task.ID, Reason: executor.LeaseLossOwnerMismatch}}
			err := s.WithTx(ctx, func(tx storage.Store) error {
				if after {
					if _, err := tx.UpdateTaskLifecycle(ctx, task.ID, sessionPatch(task, model.TaskStatusBlocked)); err != nil {
						return err
					}
					inside, err := tx.GetWorkSession(ctx, ws.ID)
					if err != nil {
						return err
					}
					if inside.Status != model.WorkSessionStatusEnded {
						t.Fatal("closure escaped caller transaction")
					}
				}
				return refusal
			})
			if !errors.Is(err, refusal) {
				t.Fatalf("caller lost structured refusal: %v", err)
			}
			got, err := s.GetWorkSession(ctx, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			current, err := s.GetTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ws, got) || !reflect.DeepEqual(task, current) {
				t.Fatal("caller rollback closed a work session")
			}
		})
	}
}

func TestWorkSessionRedispatchPreservesUnmanagedSessions(t *testing.T) {
	for _, source := range []string{"manual", "cli"} {
		for _, withPredecessor := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/predecessor_%t", source, withPredecessor), func(t *testing.T) {
				s := newTestStore(t)
				ctx := context.Background()
				task := sessionTask(t, s)
				predecessorID := ""
				if withPredecessor {
					predecessorID = sessionBegin(t, s, task.ID, "daemon.enqueue").ID
				}
				unmanaged := sessionBegin(t, s, task.ID, source)
				// Put the unmanaged session first in candidate order, without sleeping.
				if _, err := s.db.Exec(`UPDATE work_sessions SET created_at=? WHERE id=?`, formatTime(unmanaged.CreatedAt.Add(time.Hour)), unmanaged.ID); err != nil {
					t.Fatal(err)
				}
				before, err := s.GetWorkSession(ctx, unmanaged.ID)
				if err != nil {
					t.Fatal(err)
				}
				params := model.BeginWorkSession{TaskID: task.ID, AgentID: "redispatch", RepoRoot: s.projectRoot, ExecutionSource: "daemon.redispatch", Metadata: map[string]string{"escalation_id": "retryable"}}
				replacement, resumed, err := s.BeginDispatchWorkSession(ctx, params)
				if err != nil {
					t.Fatal(err)
				}
				after, err := s.GetWorkSession(ctx, unmanaged.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) || after.Status != model.WorkSessionStatusActive {
					t.Errorf("redispatch changed unmanaged session: before=%+v after=%+v", before, after)
				}
				if resumed || replacement.Metadata["previous_work_session_id"] != predecessorID {
					t.Errorf("redispatch lineage references unmanaged session: got=%q want=%q resumed=%t", replacement.Metadata["previous_work_session_id"], predecessorID, resumed)
				}
				if predecessorID != "" {
					predecessor, err := s.GetWorkSession(ctx, predecessorID)
					if err != nil {
						t.Fatal(err)
					}
					if predecessor.Status != model.WorkSessionStatusAbandoned || predecessor.Metadata["terminal_reason"] != "superseded" {
						t.Fatalf("managed predecessor was not superseded: %+v", predecessor)
					}
				}
				retry, resumed, err := s.BeginDispatchWorkSession(ctx, params)
				if err != nil {
					t.Fatal(err)
				}
				if !resumed || retry.ID != replacement.ID || retry.Metadata["previous_work_session_id"] != predecessorID {
					t.Fatalf("same-escalation resume changed attempt or lineage: %+v resumed=%t", retry, resumed)
				}
				after, err = s.GetWorkSession(ctx, unmanaged.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("same-escalation resume changed unmanaged session")
				}
			})
		}
	}
}
