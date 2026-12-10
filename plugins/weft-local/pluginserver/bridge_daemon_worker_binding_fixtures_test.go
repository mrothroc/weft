package pluginserver

import (
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Compatibility accessors are for private fixtures, never handler selections.
func (b *daemonWorkerBackend) ownerTaskSvc() *service.TaskService { return b.snapshotBinding().taskSvc }
func (b *daemonWorkerBackend) ownerLeaser() *sqlite.SQLiteTaskLeaser {
	return b.snapshotBinding().leaser
}
func (b *daemonWorkerBackend) ownerReporter() *scheduler.LocalTaskSource {
	return b.snapshotBinding().reporter
}
func (b *daemonWorkerBackend) ownerID() string { return b.snapshotBinding().workerID }
