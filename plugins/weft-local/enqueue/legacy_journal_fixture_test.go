package enqueue_test

import (
	"testing"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// guardedQueueFixture uses the same production authority factory as embedded
// storage; the queue, reservation and receipt share this existing store.
func guardedQueueFixture(t *testing.T, store *sqlite.SQLiteStore) mcp.LocalQueueEnqueuer {
	t.Helper()
	tasks := service.NewTaskService(service.DepsFromFullStore(store))
	backend, err := enqueue.NewGuardedSQLiteEnqueuer(store, tasks.NewDispatchLifecycleBackend(store))
	if err != nil {
		t.Fatal(err)
	}
	return backend
}
