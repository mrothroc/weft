package daemonproto

import public "wefthq.dev/weft/core/plugin/daemonproto"

// Completion-lock protocol method names. Served by the plugin's
// bridge_daemon_lock.go handlers (claim-for-locker + LockedBy ceremony);
// driven by the host's storeTaskLocker so executors cannot bypass gate
// evaluation by completing tasks directly.
const (
	MethodDaemonLock   = "daemon_lock"
	MethodDaemonUnlock = "daemon_unlock"
)

// LockParams is the daemon_lock / daemon_unlock request. Both methods return
// a null result on success.
type LockParams struct {
	public.WorkerExecutionBinding
	TaskID   string `json:"task_id"`
	LockerID string `json:"locker_id"`
}
