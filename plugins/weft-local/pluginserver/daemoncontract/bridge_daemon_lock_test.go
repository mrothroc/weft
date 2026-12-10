package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// daemonproto.LockParams mirrors the plugin-side daemonproto.LockParams wire shape. Copied
// here (the plugin package's unexported type is not importable) so a drift in
// the daemon_lock / daemon_unlock request contract fails this test.
type daemonLockParamsWire struct {
	TaskID   string `json:"task_id"`
	LockerID string `json:"locker_id"`
}

const lockTestLockerID = servertest.WorkerID

// TestDaemonLock_RoundTrip asserts daemon_lock claims the task for the locker
// and sets LockedBy, and daemon_unlock clears it.
func TestDaemonLock_RoundTrip(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	registerTestWorker(h, t)
	leaseTaskToken(h, t)

	// Lock.
	resp := h.Call("daemon_lock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
	if resp.Error != nil {
		t.Fatalf("daemon_lock error: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	locked, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get locked task: %v", err)
	}
	if locked.LockedBy != lockTestLockerID {
		t.Fatalf("LockedBy = %q, want %q", locked.LockedBy, lockTestLockerID)
	}
	// claimForLocker must have claimed the task for the locker before locking.
	if locked.ClaimedBy != lockTestLockerID {
		t.Fatalf("ClaimedBy = %q, want %q (lock must claim for locker)", locked.ClaimedBy, lockTestLockerID)
	}
	if locked.Status != model.TaskStatusClaimed && locked.Status != model.TaskStatusInProgress {
		t.Fatalf("status = %q, want claimed/in_progress after lock", locked.Status)
	}

	// Unlock.
	resp = h.Call("daemon_unlock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
	if resp.Error != nil {
		t.Fatalf("daemon_unlock error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	unlocked, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get unlocked task: %v", err)
	}
	if unlocked.LockedBy != "" {
		t.Fatalf("LockedBy after unlock = %q, want empty", unlocked.LockedBy)
	}
}

// TestDaemonLock_Idempotent asserts re-locking by the same locker and
// re-unlocking are benign successes that leave LockedBy stable.
func TestDaemonLock_Idempotent(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	registerTestWorker(h, t)
	leaseTaskToken(h, t)

	for i := 0; i < 2; i++ {
		resp := h.Call("daemon_lock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
		if resp.Error != nil {
			t.Fatalf("daemon_lock #%d error: %s: %s", i, resp.Error.Code, resp.Error.Message)
		}
	}
	locked, _ := h.TaskSvc.Get(context.Background(), taskID)
	if locked.LockedBy != lockTestLockerID {
		t.Fatalf("LockedBy after double-lock = %q, want %q", locked.LockedBy, lockTestLockerID)
	}

	for i := 0; i < 2; i++ {
		resp := h.Call("daemon_unlock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
		if resp.Error != nil {
			t.Fatalf("daemon_unlock #%d error: %s: %s", i, resp.Error.Code, resp.Error.Message)
		}
	}
	unlocked, _ := h.TaskSvc.Get(context.Background(), taskID)
	if unlocked.LockedBy != "" {
		t.Fatalf("LockedBy after double-unlock = %q, want empty", unlocked.LockedBy)
	}
}

// TestDaemonLock_MissingParams asserts the handler rejects empty task_id /
// locker_id with INVALID_PARAMS rather than silently locking nothing.
func TestDaemonLock_MissingParams(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	resp := h.Call("daemon_lock", daemonLockParamsWire{TaskID: "", LockerID: "x"})
	if resp.Error == nil || resp.Error.Code != "INVALID_PARAMS" {
		t.Fatalf("daemon_lock with empty task_id = %+v, want INVALID_PARAMS", resp.Error)
	}
}

// TestDaemonUnlock_MissingParams asserts daemon_unlock rejects an empty
// locker_id (now required for the ownership check) with INVALID_PARAMS instead
// of clearing a lock anonymously.
func TestDaemonUnlock_MissingParams(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	resp := h.Call("daemon_unlock", daemonLockParamsWire{TaskID: taskID, LockerID: ""})
	if resp.Error == nil || resp.Error.Code != "INVALID_PARAMS" {
		t.Fatalf("daemon_unlock with empty locker_id = %+v, want INVALID_PARAMS", resp.Error)
	}
}

// TestDaemonLock_ForeignClaimRejected asserts claimForLocker refuses to lock a
// task whose claim is held by a DIFFERENT owner: an agent must not be able to
// lock (and thereby shadow gate evaluation on) a task claimed by another agent.
// LockedBy must remain unset after the rejected lock.
func TestDaemonLock_ForeignClaimRejected(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	registerTestWorker(h, t)
	leaseTaskToken(h, t)

	// Another agent claims the task first.
	if _, err := h.TaskSvc.Claim(context.Background(), taskID, "other-agent"); err != nil {
		t.Fatalf("seed foreign claim: %v", err)
	}

	resp := h.Call("daemon_lock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
	if resp.Error == nil || resp.Error.Code != "CONFLICT" {
		t.Fatalf("daemon_lock on foreign-claimed task = %+v, want CONFLICT", resp.Error)
	}

	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.LockedBy != "" {
		t.Fatalf("LockedBy = %q after rejected lock, want empty", task.LockedBy)
	}
	if task.ClaimedBy != "other-agent" {
		t.Fatalf("ClaimedBy = %q after rejected lock, want %q (claim must be untouched)", task.ClaimedBy, "other-agent")
	}
}

// TestDaemonLock_OwnClaimIsIdempotent asserts that locking a task already
// claimed by the SAME locker remains a benign no-op (re-lock by the owner).
func TestDaemonLock_OwnClaimIsIdempotent(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	registerTestWorker(h, t)
	leaseTaskToken(h, t)

	if _, err := h.TaskSvc.Claim(context.Background(), taskID, lockTestLockerID); err != nil {
		t.Fatalf("seed own claim: %v", err)
	}

	resp := h.Call("daemon_lock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
	if resp.Error != nil {
		t.Fatalf("daemon_lock on own-claimed task error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.LockedBy != lockTestLockerID {
		t.Fatalf("LockedBy = %q, want %q", task.LockedBy, lockTestLockerID)
	}
}

// TestDaemonUnlock_ForeignLockerRejected asserts handleUnlock refuses to clear
// a lock held by a different locker: only the lock holder may release it. The
// lock must survive the rejected unlock.
func TestDaemonUnlock_ForeignLockerRejected(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)
	registerTestWorker(h, t)
	leaseTaskToken(h, t)

	// Locker A acquires the lock.
	resp := h.Call("daemon_lock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
	if resp.Error != nil {
		t.Fatalf("daemon_lock error: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	// Locker B attempts to release A's lock.
	resp = h.Call("daemon_unlock", daemonLockParamsWire{TaskID: taskID, LockerID: "intruder-locker"})
	if resp.Error == nil || resp.Error.Code != "CONFLICT" {
		t.Fatalf("daemon_unlock by foreign locker = %+v, want CONFLICT", resp.Error)
	}

	task, err := h.TaskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.LockedBy != lockTestLockerID {
		t.Fatalf("LockedBy = %q after rejected unlock, want %q (lock must survive)", task.LockedBy, lockTestLockerID)
	}

	// The true owner can still release it.
	resp = h.Call("daemon_unlock", daemonLockParamsWire{TaskID: taskID, LockerID: lockTestLockerID})
	if resp.Error != nil {
		t.Fatalf("owner daemon_unlock error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	unlocked, _ := h.TaskSvc.Get(context.Background(), taskID)
	if unlocked.LockedBy != "" {
		t.Fatalf("LockedBy after owner unlock = %q, want empty", unlocked.LockedBy)
	}
}

// TestDaemonUnlock_AlreadyClearedIsIdempotent asserts unlocking a task with no
// lock held is a benign success for any locker (no ownership to violate).
func TestDaemonUnlock_AlreadyClearedIsIdempotent(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{"prompt":"x"}`), executor.TaskContract{}, "claude", nil)

	// No lock has ever been taken; any locker may unlock the (already-clear) task.
	resp := h.Call("daemon_unlock", daemonLockParamsWire{TaskID: taskID, LockerID: "any-locker"})
	if resp.Error != nil {
		t.Fatalf("daemon_unlock on unlocked task error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
}
