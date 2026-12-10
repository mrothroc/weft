package pluginserver

import (
	"context"
	"encoding/json"

	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/timefmt"

	"wefthq.dev/weft/internal/daemon/session"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func recoveryFixture(t *testing.T, decorate ...func(*pluginsqlite.SQLiteStore) storage.Store) (*redispatchFixture, *daemonLifecycleBackend) {
	t.Helper()
	schedulerPrivateHome(t)
	root := t.TempDir()
	store, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	pluginStore := store
	for _, wrap := range decorate {
		pluginStore = wrap(store.(*pluginsqlite.SQLiteStore))
	}
	p, err := weftlocal.New("", weftlocal.WithStore(pluginStore), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	q, err := newDaemonSchedulerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	life, err := newDaemonLifecycleBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(t.Context(), model.CreateProject{Name: "recovery"})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: proj.ID, Name: "active", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	return &redispatchFixture{plugin: p, backend: q, taskSvc: service.NewTaskService(service.DepsFromFullStore(store)), store: store.(*pluginsqlite.SQLiteStore), projectID: proj.ID, releaseID: rel.ID}, life
}

type recoveryLifecycle struct {
	backend  *daemonLifecycleBackend
	released chan string
	errors   chan error
}

func (l *recoveryLifecycle) Release(ctx context.Context, id string) error {
	raw, _ := json.Marshal(daemonproto.TaskIDParams{TaskID: id})
	_, err := l.backend.handleReleaseClaim(ctx, raw)
	if err != nil && l.errors != nil {
		l.errors <- err
	}
	if err == nil && l.released != nil {
		select {
		case l.released <- id:
		default:
		}
	}
	return err
}
func (l *recoveryLifecycle) ListTimedOutTasks(ctx context.Context, cutoff time.Time) ([]string, error) {
	raw, _ := json.Marshal(daemonproto.TaskListTimedOutParams{ClaimedBefore: cutoff})
	data, err := l.backend.handleListTimedOut(ctx, raw)
	if err != nil {
		return nil, err
	}
	var out daemonproto.TaskListTimedOutResult
	err = json.Unmarshal(data, &out)
	return out.TaskIDs, err
}

func TestSchedulerTimeout_RecordedOutcomeIsUntouched(t *testing.T) {
	for _, state := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusCancelled, model.TaskStatusBlocked} {
		t.Run(string(state), func(t *testing.T) {
			f, b := recoveryFixture(t)
			id := f.createTask(t, "ended")
			if _, err := f.taskSvc.Claim(t.Context(), id, "daemon"); err != nil {
				t.Fatal(err)
			}
			// Discover before the terminal write, then run the actual release handler.
			lc := &recoveryLifecycle{backend: b}
			ids, err := lc.ListTimedOutTasks(t.Context(), time.Now().Add(time.Hour))
			if err != nil || len(ids) != 1 {
				t.Fatalf("candidate: %v %v", ids, err)
			}
			if state == model.TaskStatusCompleted {
				if _, err := f.taskSvc.TransitionTask(t.Context(), id, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, ChangedBy: "daemon"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = f.taskSvc.TransitionTask(t.Context(), id, service.TaskTransitionCommand{Status: state, ChangedBy: "daemon", Force: true}); err != nil {
				t.Fatal(err)
			}
			before, _ := f.store.GetTask(t.Context(), id)
			if err = lc.Release(t.Context(), id); err != nil {
				t.Fatalf("recorded outcome must be resolved without release: %v", err)
			}
			after, _ := f.store.GetTask(t.Context(), id)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("timeout release changed a recorded outcome")
			}
		})
	}
}

func TestSchedulerTimeout_ForeignClaimsUntouched(t *testing.T) {
	for _, owner := range []string{"worker", "daemon:redispatch", "daemon"} {
		t.Run(owner, func(t *testing.T) {
			f, b := recoveryFixture(t)
			id := f.createTask(t, "held")
			if _, err := f.taskSvc.Claim(t.Context(), id, owner); err != nil {
				t.Fatal(err)
			}
			if owner == "daemon" {
				if _, err := f.store.DB().ExecContext(t.Context(), "INSERT INTO task_queue(id,task_id,task_spec,status,priority,created_at) VALUES(?,?,'{}','pending',0,?)", "pool-hold", id, timefmt.Format(time.Now())); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := f.store.GetTask(t.Context(), id)
			lc := &recoveryLifecycle{backend: b}
			_ = lc.Release(t.Context(), id)
			after, _ := f.store.GetTask(t.Context(), id)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("timeout released a foreign execution hold")
			}
		})
	}
}

func TestSchedulerTimeout_ForeignClaimsUntouched_SameActorPool(t *testing.T) {
	f, b := recoveryFixture(t)
	id := f.createTask(t, "scheduler-to-pool")
	if _, err := f.taskSvc.Claim(t.Context(), id, "daemon"); err != nil {
		t.Fatal(err)
	}
	schedulerClaim, err := f.store.GetTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	audit := newExecutionMutationAudit()
	t.Cleanup(func() { audit.check(t) })
	pool := &terminalLockFixture{t: t, audit: audit, store: f.store, root: b.projectRoot, taskID: id}
	pool.b = pool.backend("daemon")
	pool.payload, err = queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"prompt":"probe"}`), RequiredEngine: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	pool.lease = pool.acquire(pool.b)
	redispatchRaceMustCall(t, pool.b.handleExecutionLock, pool.lockParams(pool.lease, "daemon"))
	before, err := f.store.GetTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if before.ClaimedBy != "daemon" || before.ClaimedAt == nil || schedulerClaim.ClaimedAt == nil || !before.ClaimedAt.Equal(*schedulerClaim.ClaimedAt) {
		t.Fatal("pool acquisition did not preserve scheduler-looking claim epoch")
	}
	err = (&recoveryLifecycle{backend: b}).Release(t.Context(), id)
	if err == nil || !strings.Contains(err.Error(), "another execution hold") {
		t.Fatalf("same-actor pool hold not classified: %v", err)
	}
	after, err := f.store.GetTask(t.Context(), id)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("timeout changed a live same-actor pool acquisition")
	}
	// The same worker can still renew its authenticated acquisition afterward.
	redispatchRaceMustCall(t, pool.b.handleRenew, redispatchRaceBinding(pool.lease))
}

func TestSchedulerTimeout_ForeignClaimsUntouched_Adhoc(t *testing.T) {
	f, b := recoveryFixture(t)
	id := f.createTask(t, "ad hoc held")
	if _, err := f.taskSvc.Claim(t.Context(), id, "daemon"); err != nil {
		t.Fatal(err)
	}
	issuer := conformancetest.NewAdhocIssuer(t)
	if err := f.store.WithTx(t.Context(), func(tx storage.Store) error {
		if err := pluginsqlite.AdhocTaskWriter(t.Context(), tx); err != nil {
			return err
		}
		scope, e := pluginsqlite.AdhocTaskScope(t.Context(), tx, daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: b.projectRoot}, id)
		if e != nil {
			return e
		}
		return pluginsqlite.ReserveAdhocReferenceGuard(t.Context(), tx, issuer.Sign(t, issuer.Operation(scope, "reserve", "operation")))
	}); err != nil {
		t.Fatal(err)
	}
	before, err := f.store.GetTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	err = (&recoveryLifecycle{backend: b}).Release(t.Context(), id)
	if err == nil || !strings.Contains(err.Error(), "another execution hold") {
		t.Fatalf("ad hoc authority not classified: %v", err)
	}
	after, err := f.store.GetTask(t.Context(), id)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("timeout changed ad hoc task")
	}
	var guards int
	if err = f.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM adhoc_task_guards WHERE task_id=?", id).Scan(&guards); err != nil || guards != 1 {
		t.Fatalf("ad hoc guard lost: %d %v", guards, err)
	}
}

func TestSchedulerRuntime_PreAdmissionReaperHasNoAuthority(t *testing.T) {
	f, b := recoveryFixture(t)
	id := f.createTask(t, "durable orphan")
	if _, err := f.taskSvc.Claim(t.Context(), id, "daemon"); err != nil {
		t.Fatal(err)
	}
	before, err := f.store.GetTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := f.backend.queue.ReapExpiredLeases(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if summary.Released != 0 || summary.Retired != 0 {
		t.Fatalf("fresh provider recovered claims without leases: %+v", summary)
	}
	after, err := b.taskStore.GetTask(t.Context(), id)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("fresh provider scan touched durable predecessor claim")
	}
}

func TestSchedulerTimeout_ReleaseConflictDefers(t *testing.T) {
	f, b := recoveryFixture(t)
	id := f.createTask(t, "writer conflict")
	if _, err := f.taskSvc.Claim(t.Context(), id, "daemon"); err != nil {
		t.Fatal(err)
	}
	before, err := f.store.GetTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	// Fault at the actual typed lifecycle UPDATE, after its writer-reserved read.
	if _, err = f.store.DB().ExecContext(t.Context(), `CREATE TRIGGER refuse_recovery BEFORE UPDATE OF status ON tasks WHEN NEW.status='todo' BEGIN SELECT RAISE(ABORT,'lifecycle version conflict'); END`); err != nil {
		t.Fatal(err)
	}
	lc := &recoveryLifecycle{backend: b}
	tr := session.NewTracker()
	td := session.NewTimeoutDetector(tr, time.Second, time.Second, lc.Release)
	// The authoritative release path must reject a writer failure without falsely
	// reporting recovery or rewriting the task. Discovery was already successful.
	td.SetTaskLister(recoveryCandidate{id: id})
	if got := td.CheckOnceContext(t.Context()); len(got) != 0 {
		t.Fatalf("failed typed write counted recovered: %v", got)
	}
	after, err := f.store.GetTask(t.Context(), id)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("writer conflict changed task")
	}
	if _, err = f.store.DB().ExecContext(t.Context(), "DROP TRIGGER refuse_recovery"); err != nil {
		t.Fatal(err)
	}
	if got := td.CheckOnceContext(t.Context()); len(got) != 1 || got[0] != id {
		t.Fatalf("later recovery did not progress: %v", got)
	}
}

type recoveryCandidate struct{ id string }

func (c recoveryCandidate) ListTimedOutTasks(context.Context, time.Time) ([]string, error) {
	return []string{c.id}, nil
}
