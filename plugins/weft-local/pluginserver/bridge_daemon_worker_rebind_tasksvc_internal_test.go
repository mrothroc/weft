package pluginserver

import (
	"context"
	"sync"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// These in-package tests exercise the backend DIRECTLY rather than through the
// RPC surface. That distinction is the point: every worker handler takes the
// backend lock again right after reading the root-derived task service
// (ownerID, ownerLeaser, ownerReporter), and those acquire/release pairs hand
// the race detector happens-before edges that hide an unsynchronized read. A
// loop that calls the accessor and NOTHING else has no such edge, so a read
// that ignores the lock is observable to -race. The external, RPC-level test of
// the same subject covers deadlock and panic only.

// TestDaemonWorker_RebindTaskSvcAccessorRaceIsDetectable is the -race guard for
// the task-service swap: readers hammer the accessor with no other lock-taking
// call in the loop while a writer registers alternating project roots, so every
// write rebuilds the service. If the accessor read the field unlocked, the
// detector reports a data race here. Bounded so it stays fast under -race.
func TestDaemonWorker_RebindTaskSvcAccessorRaceIsDetectable(t *testing.T) {
	t.Parallel()
	store := newRebindInternalStore(t)
	b := newRebindInternalBackend(t, store)

	rootA := t.TempDir()
	rootB := t.TempDir()

	const (
		readers    = 4
		iterations = 2000
	)

	var wg sync.WaitGroup

	// Writer: alternate two distinct non-empty roots, so every bind rebuilds.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			root := rootA
			if i%2 == 1 {
				root = rootB
			}
			if err := b.bindOwner("race-worker", root, []string{"codex", "engine"}); err != nil {
				t.Errorf("bindOwner(%q) failed: %v", root, err)
				return
			}
		}
	}()

	// Readers: ONLY the accessor, and the value is used, so the read cannot be
	// optimized away. No other b.mu-taking call appears in the loop body.
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				if b.ownerTaskSvc() == nil {
					t.Error("ownerTaskSvc() returned nil while a rebind was in flight")
					return
				}
			}
		}()
	}

	wg.Wait()
}

// TestDaemonWorker_RebindTaskSvcOldServiceStaysUsable proves the property that
// makes the swap safe: the store is shared and outlives every task service, so
// the service a caller already holds keeps working after a rebind — nothing is
// closed mid-flight and the write lands in the same store the new service reads.
func TestDaemonWorker_RebindTaskSvcOldServiceStaysUsable(t *testing.T) {
	t.Parallel()
	store := newRebindInternalStore(t)
	b := newRebindInternalBackend(t, store)
	ctx := context.Background()

	// Seed a task through the shared store so both services can see it.
	projSvc := service.NewProjectService(store)
	proj, err := projSvc.Create(ctx, model.CreateProject{Name: "rebind-internal-project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	task, err := b.ownerTaskSvc().Create(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "rebind internal task",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	svcOld := b.ownerTaskSvc()

	// Rebind to a DIFFERENT non-empty root, forcing a rebuild.
	if err := b.bindOwner("rebind-worker", t.TempDir(), []string{"codex", "engine"}); err != nil {
		t.Fatalf("bindOwner failed: %v", err)
	}
	svcNew := b.ownerTaskSvc()
	if svcNew == svcOld {
		t.Fatal("ownerTaskSvc() returned the SAME service after a rebind to a new root; want a rebuilt one")
	}

	// The OLD service must still read...
	got, err := svcOld.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("old service Get after rebind failed: %v — the previous service must stay usable against the shared store", err)
	}
	if got.ID != task.ID {
		t.Fatalf("old service Get returned task %q, want %q", got.ID, task.ID)
	}

	// ...and still write.
	newTitle := "written through the previous service"
	if _, err := svcOld.UpdateData(ctx, task.ID, service.TaskDataUpdate{Fields: service.TaskDataFields{Title: &newTitle}}); err != nil {
		t.Fatalf("old service Update after rebind failed: %v — the previous service must stay usable against the shared store", err)
	}

	// The NEW service observes the write, proving they share one store.
	seen, err := svcNew.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("new service Get failed: %v", err)
	}
	if seen.Title != newTitle {
		t.Fatalf("new service title = %q, want %q (the two services must share one store)", seen.Title, newTitle)
	}
}

// newRebindInternalStore opens a real SQLite store in its own temp dir. The
// roots passed to bindOwner are separate temp dirs, so a rebuild resolves a
// definition lookup against a root the store deliberately does not live under.
func newRebindInternalStore(t *testing.T) *sqlite.SQLiteStore {
	t.Helper()
	dir := t.TempDir()
	store, err := sqlite.New(dir+"/rebind-internal.db", dir, false)
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// newRebindInternalBackend builds a real daemonWorkerBackend over the store via
// the plugin constructor, which also establishes the placeholder bind.
func newRebindInternalBackend(t *testing.T, store *sqlite.SQLiteStore) *daemonWorkerBackend {
	t.Helper()
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("construct plugin: %v", err)
	}
	b, err := newTestDaemonWorkerBackend(plugin)
	if err != nil {
		t.Fatalf("construct worker backend: %v", err)
	}
	return b
}
