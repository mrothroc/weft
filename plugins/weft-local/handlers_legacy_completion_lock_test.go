package weftlocal_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type legacyFixture struct {
	p            *weftlocal.Plugin
	s            *sqlite.SQLiteStore
	task, holder string
}

func newLegacyFixture(t *testing.T, exportEnabled ...bool) legacyFixture {
	t.Helper()
	root := t.TempDir()
	s, err := sqlite.New(filepath.Join(root, "sdlc.db"), root, len(exportEnabled) > 0 && exportEnabled[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	p, err := weftlocal.New("", weftlocal.WithStore(s), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	project, err := service.NewProjectService(s).Create(t.Context(), model.CreateProject{Name: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := service.NewTaskService(service.DepsFromFullStore(s)).Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "legacy", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	holder := "W'; UPDATE tasks SET locked_by=''; --"
	if _, err := s.DB().Exec(`UPDATE tasks SET locked_by=? WHERE id=?`, holder, task.ID); err != nil {
		t.Fatal(err)
	}
	if len(exportEnabled) > 0 && exportEnabled[0] {
		if _, err := s.UpdateTask(t.Context(), task.ID, model.UpdateTaskData{LockedBy: &holder, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
			t.Fatal(err)
		}
	}
	return legacyFixture{p, s, task.ID, holder}
}
func (f legacyFixture) unlock(t *testing.T, holder string) error {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"action": "unlock_legacy_completion_lock", "task_id": f.task, "expected_holder": holder, "agent_id": taskpolicy.CoordinatorAgentID, "operator": "test operator", "reason": "retired after quiescence"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.p.HandleRequest(t.Context(), "tasks", raw)
	return err
}
func (f legacyFixture) readTask(t *testing.T, id string) (*model.Task, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"action": "get", "task_id": id})
	if err != nil {
		return nil, err
	}
	reply, err := f.p.HandleRequest(t.Context(), "tasks", raw)
	if err != nil {
		return nil, err
	}
	var task model.Task
	err = json.Unmarshal(reply, &task)
	return &task, err
}
func (f legacyFixture) auditRows(t *testing.T) []model.WorkLog {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"action": "list_work_logs", "task_id": f.task})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := f.p.HandleRequest(t.Context(), "tasks", raw)
	if err != nil {
		t.Fatal(err)
	}
	var rows []model.WorkLog
	if err := json.Unmarshal(reply, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}
func (f legacyFixture) audits(t *testing.T) int {
	t.Helper()
	n := 0
	for _, row := range f.auditRows(t) {
		if strings.HasPrefix(row.Summary, "legacy completion lock unlocked") {
			n++
		}
	}
	return n
}

func TestTasksUnlockLegacyCompletionLockAuthorizedAndAudited(t *testing.T) {
	f := newLegacyFixture(t)
	before, err := f.readTask(t, f.task)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.unlock(t, f.holder); err != nil {
		t.Fatal(err)
	}
	after, err := f.readTask(t, f.task)
	if err != nil || after.LockedBy != "" || !after.UpdatedAt.After(before.UpdatedAt) || after.Status != before.Status || f.audits(t) != 1 {
		t.Fatal("legacy unlock committed without mandatory operator audit")
	}

	for _, row := range f.auditRows(t) {
		if strings.HasPrefix(row.Summary, "legacy completion lock unlocked") && (!strings.Contains(row.Summary, "test operator") || !strings.Contains(row.Summary, "retired after quiescence") || row.AgentName != taskpolicy.CoordinatorAgentID) {
			t.Fatal("legacy audit omitted operator/reason")
		}
	}

}
func TestTasksUnlockLegacyCompletionLockRefusesBoundRecord(t *testing.T) {
	f := newLegacyFixture(t)
	if _, err := f.s.DB().Exec(`INSERT INTO task_completion_locks VALUES(?,?,?,1,'')`, f.task, f.holder, "old-row"); err != nil {
		t.Fatal(err)
	}
	if err := f.unlock(t, f.holder); err == nil {
		t.Fatal("legacy unlock cleared a bound completion lock")
	}
	task, err := f.readTask(t, f.task)
	if err != nil || task.LockedBy != f.holder || f.audits(t) != 0 {
		t.Fatal("legacy unlock cleared a bound completion lock")
	}
}
func TestTasksUnlockLegacyCompletionLockRefusesHolderMismatch(t *testing.T) {
	f := newLegacyFixture(t)
	if err := f.unlock(t, "foreign"); err == nil {
		t.Fatal("legacy unlock accepted a mismatched holder")
	}
	if f.audits(t) != 0 {
		t.Fatal("refused legacy unlock emitted audit")
	}
}
func TestTasksUnlockLegacyCompletionLockAuditFailureRollsBack(t *testing.T) {
	f := newLegacyFixture(t)
	before, err := f.readTask(t, f.task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DB().Exec(`CREATE TRIGGER refuse_legacy_audit BEFORE INSERT ON work_logs BEGIN SELECT RAISE(ABORT,'audit refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.unlock(t, f.holder); err == nil {
		t.Fatal("legacy unlock committed without mandatory operator audit")
	}
	after, err := f.readTask(t, f.task)
	if err != nil || after.LockedBy != before.LockedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("legacy unlock committed without mandatory operator audit")
	}
}
func TestTasksUnlockLegacyCompletionLockHostileIdentifiers(t *testing.T) {
	for _, holder := range []string{"W'; UPDATE tasks SET locked_by=''; --", "W\n$(touch canary)", "'\\\""} {
		t.Run(fmt.Sprintf("%q", holder), func(t *testing.T) {
			f := newLegacyFixture(t)
			f.holder = holder
			if _, err := f.s.DB().Exec(`UPDATE tasks SET locked_by=? WHERE id=?`, holder, f.task); err != nil {
				t.Fatal(err)
			}
			canary := f.task
			hostileTask := "T'; UPDATE tasks SET locked_by=''; --\n$(touch canary)"
			if _, err := f.s.DB().Exec(`INSERT INTO tasks(id,project_id,title,status,priority,created_at,updated_at,locked_by) SELECT ?,project_id,title,status,priority,created_at,updated_at,locked_by FROM tasks WHERE id=?`, hostileTask, canary); err != nil {
				t.Fatal(err)
			}
			f.task = hostileTask

			if err := f.unlock(t, holder); err != nil {
				t.Fatal(err)
			}
			original, err := f.readTask(t, canary)
			if err != nil || original.LockedBy != holder {
				t.Fatal("hostile identifiers cleared canary task")
			}

			if f.audits(t) != 1 {
				t.Fatal("hostile holder corrupted audit")
			}
		})
	}
}

type legacySnapshotStore struct {
	storage.Store
	snapshot func(*model.Task)
}

func (s legacySnapshotStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error { return fn(legacySnapshotTx{tx, s.snapshot}) })
}

// The legacy unlock opens its snapshot-first transaction through
// storage.OptimisticTx; the wrapper forwards it with the same hook.
func (s legacySnapshotStore) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	return storage.OptimisticTx(ctx, s.Store, func(tx storage.Store) error { return fn(legacySnapshotTx{tx, s.snapshot}) })
}

func (s legacySnapshotStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	return storage.ReadTx(ctx, s.Store, fn)
}

type legacySnapshotTx struct {
	storage.Store
	snapshot func(*model.Task)
}

func (s legacySnapshotTx) GetTask(ctx context.Context, id string) (*model.Task, error) {
	task, err := s.Store.GetTask(ctx, id)
	if err == nil {
		s.snapshot(task)
	}
	return task, err
}
func (s legacySnapshotTx) CompletionLockTransaction() storage.Store { return s.Store }
func TestTasksUnlockLegacyCompletionLockOCCRaceWithBoundAdmission(t *testing.T) {
	for _, arm := range []string{"bound_admission", "stale_occ"} {
		t.Run(arm, func(t *testing.T) {
			f := newLegacyFixture(t)
			f.holder = "worker"
			if _, err := f.s.DB().Exec(`UPDATE tasks SET locked_by=? WHERE id=?`, f.holder, f.task); err != nil {
				t.Fatal(err)
			}
			var path string
			if err := f.s.DB().QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
				t.Fatal(err)
			}
			other, err := sqlite.New(path, filepath.Dir(path), false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Close() }()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			wrapper := legacySnapshotStore{f.s, func(task *model.Task) {
				once.Do(func() {
					if arm == "stale_occ" {
						task.UpdatedAt = task.UpdatedAt.Add(-time.Second)
						return
					}
					close(entered)
					<-release
				})
			}}
			paused, err := weftlocal.New("", weftlocal.WithStore(wrapper))
			if err != nil {
				t.Fatal(err)
			}
			f.p = paused
			if arm == "stale_occ" {
				if err := f.unlock(t, f.holder); err == nil {
					t.Fatal("legacy unlock accepted stale task OCC")
				}
				return
			}
			done := make(chan error, 1)
			go func() { done <- f.unlock(t, f.holder) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("legacy snapshot barrier not reached")
			}
			second, err := weftlocal.New("", weftlocal.WithStore(other), weftlocal.WithProjectRoot(filepath.Dir(path)))
			if err != nil {
				close(release)
				t.Fatal(err)
			}
			successor := legacyFixture{second, other, f.task, f.holder}
			if err := successor.unlock(t, f.holder); err != nil {
				close(release)
				t.Fatal(err)
			}
			leaser := sqlite.NewSQLiteTaskLeaser(other.DB(), "worker", []string{"codex", "engine"})
			if err := leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: f.task, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
				close(release)
				t.Fatal(err)
			}
			registry := pluginserver.NewRegistry()
			pluginserver.RegisterDaemonWorkerHandlers(registry, second)
			call := func(method string, params any) json.RawMessage {
				t.Helper()
				raw, err := json.Marshal(params)
				if err != nil {
					close(release)
					t.Fatal(err)
				}
				out, err := registry.HandleRequest(t.Context(), method, daemonproto.ComponentDaemon, method, raw)
				if err != nil {
					close(release)
					t.Fatal(err)
				}
				return out
			}
			call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "worker", Engines: []string{"codex"}, MaxParallel: 1}})
			var lease coreproto.WorkerLeaseResult
			if err := json.Unmarshal(call(coreproto.MethodWorkerLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: nativeProcessRecoveryTestHost(t), RunContractVersion: daemonproto.RunContractVersion}), &lease); err != nil {
				close(release)
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			call(daemonproto.MethodDaemonLock, daemonproto.LockParams{TaskID: f.task, LockerID: "worker", WorkerExecutionBinding: coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref}})
			before, err := successor.readTask(t, f.task)
			if err != nil {
				close(release)
				t.Fatal(err)
			}
			close(release)
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("legacy unlock cleared a concurrently bound completion lock")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("legacy action did not return after OCC race")
			}
			after, err := successor.readTask(t, f.task)
			if err != nil || after.LockedBy != before.LockedBy || !after.UpdatedAt.Equal(before.UpdatedAt) || successor.audits(t) != 1 {
				t.Fatal("legacy unlock cleared a concurrently bound completion lock")
			}
		})
	}
}

func TestTasksUnlockLegacyCompletionLockRequiresOperatorAndReason(t *testing.T) {
	for _, field := range []string{"operator", "reason", "agent_id"} {
		for _, value := range []string{"", " ", "bad\x00value", "not-coordinator"} {
			if value == "not-coordinator" && field != "agent_id" {
				continue
			}
			t.Run(field+fmt.Sprintf("=%q", value), func(t *testing.T) {
				f := newLegacyFixture(t)
				request := map[string]string{"action": "unlock_legacy_completion_lock", "task_id": f.task, "expected_holder": f.holder, "agent_id": taskpolicy.CoordinatorAgentID, "operator": "operator", "reason": "quiesced"}
				request[field] = value
				raw, err := json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.p.HandleRequest(t.Context(), "tasks", raw); err == nil {
					t.Fatal("legacy unlock accepted missing operator/reason/coordinator")
				}
				task, err := f.readTask(t, f.task)
				if err != nil || task.LockedBy != f.holder || f.audits(t) != 0 {
					t.Fatal("invalid legacy recovery changed task/audit")
				}
			})
		}
	}
}

func TestLegacyCompletionLockRecoveryPinsActualDatabase(t *testing.T) {
	a, b := newLegacyFixture(t), newLegacyFixture(t)
	if _, err := b.s.DB().Exec(`INSERT INTO tasks(id,project_id,title,status,priority,created_at,updated_at,locked_by) SELECT ?,project_id,title,status,priority,created_at,updated_at,? FROM tasks WHERE id=?`, a.task, a.holder, b.task); err != nil {
		t.Fatal(err)
	}
	b.task = a.task
	b.holder = a.holder
	var pathA, pathB string
	if err := a.s.DB().QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&pathA); err != nil {
		t.Fatal(err)
	}
	if err := b.s.DB().QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&pathB); err != nil {
		t.Fatal(err)
	}
	leaser := sqlite.NewSQLiteTaskLeaser(a.s.DB(), "worker", []string{"codex", "engine"})
	if err := leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: a.task, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
		t.Fatal(err)
	}
	r := pluginserver.NewRegistry()
	pluginserver.RegisterDaemonWorkerHandlers(r, a.p)
	call := func(method string, params any) (json.RawMessage, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		return r.HandleRequest(t.Context(), method, daemonproto.ComponentDaemon, method, raw)
	}
	if _, err := call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "worker", Engines: []string{"codex"}, MaxParallel: 1}}); err != nil {
		t.Fatal(err)
	}
	raw, err := call(coreproto.MethodWorkerLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: nativeProcessRecoveryTestHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if err != nil {
		t.Fatal(err)
	}
	var lease coreproto.WorkerLeaseResult
	if err := json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	_, err = call(daemonproto.MethodDaemonLock, daemonproto.LockParams{TaskID: a.task, LockerID: "worker", WorkerExecutionBinding: coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref}})
	if err == nil {
		t.Fatal("legacy admission did not refuse")
	}
	_, command, found := strings.Cut(err.Error(), "Recovery: ")
	if !found {
		t.Fatal("legacy refusal omitted the concrete audited recovery command")
	}
	// Test-owned dispatcher uses the CLI's verified env-first DB selection rule.
	script := strings.Replace(command, " weft ", " /bin/sh -c 'printf \"%s\" \"$WEFT_DB\"' -- ", 1)
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "WEFT_DB="+pathB)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery dispatcher: %s %v", out, err)
	}
	selected := a
	if string(out) == pathB {
		selected = b
	} else if string(out) != pathA {
		t.Fatalf("legacy recovery command selected inherited WEFT_DB instead of the opened store: %s", out)
	}
	if err := selected.unlock(t, selected.holder); err != nil {
		t.Fatal(err)
	}
	taskA, errA := a.readTask(t, a.task)
	taskB, errB := b.readTask(t, b.task)
	if errA != nil || errB != nil || taskA.LockedBy != "" || taskB.LockedBy != b.holder || a.audits(t) != 1 || b.audits(t) != 0 {
		t.Fatal("legacy recovery command selected inherited WEFT_DB instead of the opened store")
	}
}

func TestTasksUnlockLegacyCompletionLockExportsAfterCommit(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback_%t", rollback), func(t *testing.T) {
			f := newLegacyFixture(t, true)
			var dbPath string
			if err := f.s.DB().QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&dbPath); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(filepath.Dir(dbPath), ".weft", "tasks", f.task+".json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if rollback {
				if _, err := f.s.DB().Exec(`CREATE TRIGGER refuse_export_audit BEFORE INSERT ON work_logs BEGIN SELECT RAISE(ABORT,'audit refused'); END`); err != nil {
					t.Fatal(err)
				}
			}
			err = f.unlock(t, f.holder)
			if (err != nil) != rollback {
				t.Fatalf("unlock: %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if rollback {
				if string(after) != string(before) {
					t.Fatal("rolled-back legacy unlock changed JSON export")
				}
				return
			}
			var exported model.Task
			if err := json.Unmarshal(after, &exported); err != nil {
				t.Fatal(err)
			}
			task, err := f.readTask(t, f.task)
			if err != nil {
				t.Fatal(err)
			}
			if exported.LockedBy != "" || !exported.UpdatedAt.Equal(task.UpdatedAt) || f.audits(t) != 1 {
				t.Fatal("committed legacy unlock left stale JSON task export")
			}
		})
	}
}
