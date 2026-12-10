package enqueue_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	services "wefthq.dev/weft/plugins/weft-local/servicetest"
)

// receiptHostFixture forwards every lifecycle operation to the real provider on
// the same SQLite store as admission. Hooks alter delivery, never certify effects.
type receiptHostFixture struct {
	t             *testing.T
	store         *sqlite.SQLiteStore
	plugin        *weftlocal.Plugin
	registry      *pluginserver.Registry
	root, taskID  string
	deps          dispatch.Deps
	before, after func(string, json.RawMessage)
}

func newReceiptHostFixture(t *testing.T, redispatch bool) *receiptHostFixture {
	t.Helper()
	f := &receiptHostFixture{t: t, store: newTestDB(t), root: t.TempDir()}
	project, err := f.store.CreateProject(t.Context(), model.CreateProject{Name: "receipt retry", ProcessName: "simple-pipeline"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "receipt retry"})
	if err != nil {
		t.Fatal(err)
	}
	f.taskID = task.ID
	tasks := services.NewTaskService(f.store, services.WithProjectStore(f.store))
	if redispatch {
		if _, err = tasks.TransitionTask(t.Context(), task.ID, services.TaskTransitionCommand{Status: model.TaskStatusEscalated, Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	f.plugin, err = weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		t.Fatal(err)
	}
	f.registry = pluginserver.NewRegistry()
	pluginserver.RegisterPluginHandlers(f.registry, f.plugin)
	resolver, err := process.NewProcessResolver(t.Context(), f.root, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
	if err != nil {
		t.Fatal(err)
	}
	registry := hostTestRegistry(t, []executor.ExecutorConfig{{Name: "engine", Adapter: "test"}})
	queue := dispatch.NewLocalEnqueuer(registry, guardedQueueFixture(t, f.store))
	f.deps = dispatch.Deps{ProjectRoot: f.root, Enqueuer: queue, WorkSessionBeginner: sqliteWorkSessionBeginner{svc: services.NewWorkSessionService(f.store)}, Hydration: &dispatch.DispatchDeps{Lifecycle: newHostDispatchLifecycle(tasks), Hydrator: &hostMockHydrator{}}, ProcessResolver: resolver, ConsumerLiveness: &retryLifecycle{now: time.Now().UTC()}, PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}}
	if redispatch {
		if err = os.MkdirAll(filepath.Join(f.root, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		esc, err := escalation.NewStore(filepath.Join(f.root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = esc.Close() })
		if _, err = esc.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: task.ID, ExecutorName: "engine", Question: "retry"}); err != nil {
			t.Fatal(err)
		}
		f.deps.EscalationProvider = esc
	}
	return f
}
func (f *receiptHostFixture) invoke(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if f.before != nil {
		f.before(method, raw)
	}
	result, err := f.registry.HandleRequest(ctx, "receipt-fixture", "daemon", method, raw)
	if f.after != nil {
		f.after(method, raw)
	}
	return result, err
}
func (f *receiptHostFixture) effects(kind string) int {
	f.t.Helper()
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind=?", kind).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}
