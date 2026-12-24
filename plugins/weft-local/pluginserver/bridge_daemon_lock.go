package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// The completion-lock protocol wire contract (daemon_lock / daemon_unlock +
// LockParams) is the shared declaration in internal/daemon/daemonproto —
// imported by these handlers AND the host's protocol-backed task locker
// (internal/cli/daemon_scheduler.go storeTaskLocker) so the two sides cannot
// drift. Both methods return a null result on success.

// taskLockBackend serves the daemon_lock / daemon_unlock protocol from inside
// the plugin process, backed by the plugin's own SQLite store + TaskService.
// It is the server-side mirror of internal/cli's storeTaskLocker: locking sets
// the task's LockedBy field (after ensuring the locker owns the claim) so an
// executor cannot bypass gate evaluation by calling `weft tasks complete`
// directly; unlocking clears it.
type taskLockBackend struct {
	taskSvc       *service.TaskService
	store         storage.TaskStore
	unlockReceipt *executionUnlockReceipt
	lockReceipt   *sqlite.CompletionLock
	lockHeld      bool
}

type executionUnlockReceipt struct {
	params   daemonproto.LockParams
	released bool
}

// newTaskLockBackend constructs the lock backend from the plugin's open store.
// It reuses the SAME storage.TaskStore the other handlers use (single DB
// opener — preserving the single-writer schema-version invariant).
func newTaskLockBackend(p *weftlocal.Plugin) (*taskLockBackend, error) {
	store := p.Store()
	return &taskLockBackend{
		taskSvc: service.NewTaskService(service.DepsFromFullStore(store)),
		store:   store,
	}, nil
}

// RegisterDaemonLockHandlers wires the daemon_lock / daemon_unlock handlers onto
// the "daemon" component of the registry, extending the already-advertised
// daemon component (alongside daemon.enqueue and the worker_* handlers). Returns
// the components registered (["daemon"]) for InitResponse merge. A construction
// failure (e.g. a store that does not satisfy TaskStore) is returned as an
// error so the plugin process exits cleanly at boot (cmd/weft-local/main.go)
// instead of panicking from a subprocess.
func RegisterDaemonLockHandlers(r *Registry, p *weftlocal.Plugin) ([]string, error) {
	r.mu.RLock()
	_, worker := r.handlers[key(daemonproto.ComponentDaemon, daemonproto.MethodWorkerRegister)]
	r.mu.RUnlock()
	if worker {
		return []string{daemonproto.ComponentDaemon}, nil
	}
	b, err := newTaskLockBackend(p)
	if err != nil {
		return nil, fmt.Errorf("RegisterDaemonLockHandlers: %w", err)
	}
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodDaemonLock, b.handleLock)
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodDaemonUnlock, b.handleUnlock)
	return []string{daemonproto.ComponentDaemon}, nil
}

// handleLock claims the task for the locker (if not already held) and sets
// LockedBy. It mirrors internal/cli storeTaskLocker.LockTask exactly so the
// protocol-backed path is behaviorally identical to the in-process locker.
func (b *taskLockBackend) handleLock(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	if store, ok := b.store.(storage.Store); ok && !sqlite.IsTransaction(store) {
		var result json.RawMessage
		err := store.WithTx(ctx, func(tx storage.Store) error {
			scoped := &taskLockBackend{store: tx, taskSvc: b.taskSvc.InTransaction(tx), lockReceipt: b.lockReceipt}
			var err error
			result, err = scoped.handleLock(ctx, params)
			return err
		})
		return result, err
	}
	var p daemonproto.LockParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" || p.LockerID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "daemon_lock requires task_id and locker_id")
	}
	if p.ExecutionID == "" || p.Lease == nil || b.lockReceipt == nil {
		return nil, workerProtocolError("CONFLICT", "completion lock requires authenticated acquisition")
	}
	current, err := b.store.GetTask(ctx, p.TaskID)
	if err != nil {
		return nil, mapLockStoreError(err)
	}
	if current.LockedBy != "" && current.LockedBy != p.LockerID {
		return nil, workerProtocolError("CONFLICT", "completion lock is held by another owner")
	}
	if _, err := b.taskSvc.AdoptRedispatchClaim(ctx, p.TaskID, p.LockerID, "adopted redispatch claim for completion lock"); err != nil {
		return nil, mapLockStoreError(err)
	}
	claimedFrom, err := b.claimForLocker(ctx, p.TaskID, p.LockerID)
	if err != nil {
		return nil, mapLockStoreError(err)
	}
	task, err := b.store.GetTask(ctx, p.TaskID)
	if err != nil {
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	if _, err := b.store.UpdateTask(ctx, p.TaskID, model.UpdateTaskData{
		LockedBy:          &p.LockerID,
		ExpectedUpdatedAt: &task.UpdatedAt,
	}); err != nil {
		return nil, mapLockStoreError(err)
	}
	if err := sqlite.RecordCompletionLock(ctx, b.store, *b.lockReceipt); err != nil {
		return nil, mapLockStoreError(err)
	}
	if err := b.taskSvc.BeginPoolDispatchedWork(ctx, p.TaskID, p.LockerID, p.ExecutionID, claimedFrom); err != nil {
		return nil, mapLockStoreError(err)
	}
	return nil, nil
}

// handleUnlock clears LockedBy. It mirrors storeTaskLocker.UnlockTask: a
// set-to-empty is idempotent, so re-unlocking is a benign success. Before
// clearing the lock it verifies the requesting locker owns it — only the
// lock holder (or the coordinator override sentinel) may release a lock, so
// one agent cannot release a lock held by another. An already-cleared lock is
// an idempotent success regardless of locker_id.
func (b *taskLockBackend) handleUnlock(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var receiptParams daemonproto.LockParams
	if err := decodeWorkerParams(params, &receiptParams); err != nil {
		return nil, err
	}
	if receiptParams.ExecutionID != "" {
		receipt := b.unlockReceipt
		if receipt == nil || receiptParams.Lease == nil || receipt.params.Lease == nil || receiptParams.ExecutionID != receipt.params.ExecutionID || *receiptParams.Lease != *receipt.params.Lease || receiptParams.TaskID != receipt.params.TaskID || receiptParams.LockerID != receipt.params.LockerID {
			return nil, workerProtocolError("CONFLICT", "unlock requires the captured acquired lock")
		}
		if receipt.released {
			return nil, nil
		}
	}

	if store, ok := b.store.(storage.Store); ok && !sqlite.IsTransaction(store) {
		var result json.RawMessage
		err := store.WithTx(ctx, func(tx storage.Store) error {
			scoped := &taskLockBackend{store: tx, taskSvc: b.taskSvc.InTransaction(tx), unlockReceipt: b.unlockReceipt, lockReceipt: b.lockReceipt, lockHeld: b.lockHeld}
			var err error
			result, err = scoped.handleUnlock(ctx, params)
			return err
		})
		return result, err
	}
	var p daemonproto.LockParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" || p.LockerID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "daemon_unlock requires task_id and locker_id")
	}
	task, err := b.store.GetTask(ctx, p.TaskID)
	if err != nil {
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	if b.lockReceipt == nil {
		record, err := sqlite.ReadCompletionLock(ctx, b.store, p.TaskID)
		if err != nil {
			return nil, mapLockStoreError(err)
		}
		if task.LockedBy == "" && record == nil {
			return nil, nil
		}
		return nil, workerProtocolError("CONFLICT", "held completion lock requires authenticated acquisition")
	}
	if err := sqlite.ClearCompletionLock(ctx, b.store, *b.lockReceipt, b.lockHeld, false); err != nil {
		return nil, completionLockError(ctx, b.store, err)
	}

	return nil, nil
}

// mapLockStoreError maps a store error from the LockedBy UpdateTask write onto
// a wire protocol code. A stale optimistic-concurrency token surfaces as
// model.ErrConflict and is reported as CONFLICT (a concurrent writer raced the
// lock/unlock) rather than INTERNAL; any other error stays INTERNAL.
func mapLockStoreError(err error) error {
	if refusal := releasePolicyProtocolError(err); refusal != nil {
		return refusal
	}
	if errors.Is(err, model.ErrConflict) {
		return workerProtocolError("CONFLICT", err.Error())
	}
	return workerProtocolError("INTERNAL", err.Error())
}

// claimForLocker ensures the locker owns the task's claim before LockedBy is
// set, so an agent cannot lock a task whose claim is held by a different owner:
//   - a malformed claimed row (claimed status but empty owner / nil ClaimedAt)
//     is repaired then claimed (the repair fixes a zombie, not a legitimate
//     foreign owner);
//   - an already claimed / in-progress row held by the SAME locker (or by the
//     coordinator override sentinel) is a no-op, so re-locking by the owner is
//     idempotent;
//   - an already claimed / in-progress row held by a DIFFERENT owner is
//     rejected with a conflict — the lock contract requires the locker to own
//     the claim;
//   - any other claimable status is claimed for the locker.
func (b *taskLockBackend) claimForLocker(ctx context.Context, taskID, lockerID string) (model.TaskStatus, error) {
	task, err := b.store.GetTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	if task.Status == model.TaskStatusClaimed && (task.ClaimedBy == "" || task.ClaimedAt == nil) {
		if _, err := b.taskSvc.RepairZombie(ctx, taskID, taskpolicy.CoordinatorAgentID, "repair invalid claimed state before lock"); err != nil {
			return "", err
		}
		_, err := b.taskSvc.ClaimForCompletionLock(ctx, taskID, lockerID)
		return "", err
	}
	if task.Status == model.TaskStatusClaimed || task.Status == model.TaskStatusInProgress {
		// Verify ownership: only the current claim holder (or the coordinator
		// override sentinel) may lock an already-claimed task. A foreign owner
		// must not have its claim silently shadowed by another agent's lock.
		if !taskpolicy.CanOverrideClaimOwner(task.ClaimedBy, lockerID) {
			return "", fmt.Errorf("task %s is claimed by %q, not %q: cannot lock for a non-owning locker: %w",
				taskID, task.ClaimedBy, lockerID, model.ErrConflict)
		}
		return "", nil
	}
	_, err = b.taskSvc.ClaimForCompletionLock(ctx, taskID, lockerID)
	return task.Status, err
}

func (b *daemonWorkerBackend) handleExecutionLock(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "lock", (*daemonWorkerBackend).handleExecutionLock)
	}
	var p daemonproto.LockParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" || p.LockerID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "daemon_lock requires task_id and locker_id")
	}
	if p.ExecutionID == "" || p.Lease == nil || p.LockerID != fixed.workerID {
		return nil, workerProtocolError("CONFLICT", "completion lock requires authenticated acquisition")
	}
	b.mu.Lock()
	capture, known := b.executions[p.ExecutionID]
	b.mu.Unlock()
	if !known {
		return nil, workerProtocolError("CONFLICT", "unknown acquisition")
	}
	want, err := sqlite.CompletionLockFor(p.TaskID, p.LockerID, capture.root, capture.storageRef)
	if err != nil {
		return nil, mapLockStoreError(err)
	}
	retired, err := fixed.leaser.PrepareCompletionLock(ctx, b.store, want)
	if err != nil {
		return nil, completionLockError(ctx, b.store, err)
	}
	if retired != "" {
		if err := fixed.taskSvc.ReclaimCompletionLockClaim(ctx, p.TaskID, retired, p.LockerID); err != nil {
			return nil, mapLockStoreError(err)
		}
	}
	return (&taskLockBackend{store: b.store, taskSvc: fixed.taskSvc, lockReceipt: &want}).handleLock(ctx, params)
}
func (b *daemonWorkerBackend) handleExecutionUnlock(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if ctx.Value(workerMutationKey{}) == nil {
		return b.mutateExecution(ctx, params, "unlock", (*daemonWorkerBackend).handleExecutionUnlock)
	}
	var p daemonproto.LockParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.ExecutionID == "" {
		return (&taskLockBackend{store: b.store, taskSvc: fixed.taskSvc}).handleUnlock(ctx, params)
	}
	b.mu.Lock()
	capture, known := b.executions[p.ExecutionID]
	b.mu.Unlock()
	if !known || p.LockerID != capture.workerID {
		return nil, workerProtocolError("CONFLICT", "unlock requires captured acquisition")
	}
	want, err := sqlite.CompletionLockFor(p.TaskID, p.LockerID, capture.root, capture.storageRef)
	if err != nil {
		return nil, mapLockStoreError(err)
	}
	return (&taskLockBackend{store: b.store, taskSvc: fixed.taskSvc, unlockReceipt: &executionUnlockReceipt{params: p}, lockReceipt: &want, lockHeld: capture.lockHeld}).handleUnlock(ctx, params)
}

func completionLockError(ctx context.Context, store storage.TaskStore, err error) error {
	var headroom *sqlite.CompletionLockHeadroomError
	if errors.As(err, &headroom) && headroom != nil {
		path, pathErr := sqlite.CompletionLockDatabasePath(ctx, store)
		if pathErr != nil {
			return mapLockStoreError(pathErr)
		}
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || strings.ContainsRune(headroom.Holding.TaskID, 0) {
			return mapLockStoreError(errors.New("cannot render safe completion-lock inspection commands"))
		}
		q := shellQuoteWorktree
		prefix := "env " + q("WEFT_DB="+path) + " weft --db " + q(path) + " tasks "
		detail := ""
		if headroom.Status == "leased" && headroom.Holding.Generation == int64(math.MaxInt64-1) {
			detail = " Normal allocation may issue its final generation when eligible; an already-newer same-row grant fences the old holder."
		}
		return workerProtocolError("CONFLICT", headroom.Error()+detail+" Inspect: "+prefix+"get --task-id "+q(headroom.Holding.TaskID)+"; "+prefix+"list_queue --task-id "+q(headroom.Holding.TaskID)+" --all-projects")
	}

	var legacy *sqlite.LegacyCompletionLockError
	if !errors.As(err, &legacy) || legacy == nil {
		return mapLockStoreError(err)
	}
	path, pathErr := sqlite.CompletionLockDatabasePath(ctx, store)
	if pathErr != nil {
		return mapLockStoreError(pathErr)
	}
	root, rootErr := sqlite.CompletionLockProjectRoot(store)
	if rootErr != nil {
		return mapLockStoreError(rootErr)
	}
	command, renderErr := legacyCompletionLockCommand(path, root, legacy.TaskID, legacy.Holder, fmt.Sprintf("uid:%d", os.Geteuid()))
	if renderErr != nil {
		return mapLockStoreError(renderErr)
	}
	return workerProtocolError("CONFLICT", fmt.Sprintf("Task %q has a legacy completion lock held by %q with no acquisition record. Stop every weft process for this project first (daemon, worker, MCP and surviving executors). Quiesce, migrate, run this command for every legacy lock, then restart workers. Operator labels are self-asserted; verify --operator. Recovery: %s", legacy.TaskID, legacy.Holder, command))
}
func legacyCompletionLockCommand(path, root, task, holder, operator string) (string, error) {
	for _, value := range []string{path, root, task, holder, operator} {
		if strings.ContainsRune(value, 0) {
			return "", errors.New("legacy recovery command refuses NUL")
		}
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("legacy recovery requires actual file-backed database")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("legacy recovery requires actual file-backed database")
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("legacy recovery requires actual absolute project root")
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return "", errors.New("legacy recovery requires actual project directory")
	}

	q := shellQuoteWorktree
	return "(cd " + q(root) + " && env " + q("WEFT_DB="+path) + " weft --db " + q(path) + " tasks unlock_legacy_completion_lock --task-id " + q(task) + " --expected-holder " + q(holder) + " --agent-id '*coordinator*' --operator " + q(operator) + " --reason 'retired legacy completion lock')", nil
}
