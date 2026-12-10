package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// errLeaseLostUnknownExecution is a typed correlation miss so the loss-path
// classifier can map it without string matching.
var errLeaseLostUnknownExecution = errors.New("lease loss execution binding not found")

func workerOwnershipError(ctx context.Context, err error, id string) error {
	if policy := releasePolicyProtocolError(err); policy != nil {
		return retainMutationCause(policy, err)
	}
	// An ErrTxDone whose context expired is a commit deadline, not a server
	// fault. The store's leaseCommitError already joined the context cause it
	// saw into the error, so accept either that typed cause or the live context
	// state: the classification must not depend on the exact wrapper. A live
	// ErrTxDone stays a real bug signal and falls through to INTERNAL below.
	if errors.Is(err, sql.ErrTxDone) && (errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		if ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
		return retainMutationCause(workerProtocolError(transport.ProtocolCodeTimeout, "terminal commit deadline exceeded"), err)
	}
	var mismatch *service.TaskOwnerMismatch
	if !errors.As(err, &mismatch) {
		return retainMutationCause(workerProtocolError("INTERNAL", err.Error()), err)
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	return retainMutationCause(daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: id, Lease: binding.Lease, Reason: executor.LeaseLossOwnerMismatch}), err)
}

type workerExecution struct {
	binding                          executor.LeaseBinding
	sessionID, rowID, root, workerID string
	storageRef                       executor.LeaseRef
	lost                             executor.LeaseLossReason
	settled                          bool
	terminalKind                     string
	terminalDigest                   string
	lockHeld, acknowledged           bool
	pendingMutations                 int
}

func (b *daemonWorkerBackend) bindExecution(ctx context.Context, lease *executor.TaskLease, rowID, generation string) error {
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	root, owner := fixed.acquisitionRoot, fixed.workerID
	b.mu.Unlock()
	return b.bindExecutionForOwner(ctx, lease, rowID, generation, owner, root)
}

func (b *daemonWorkerBackend) bindExecutionForOwner(ctx context.Context, lease *executor.TaskLease, rowID, generation, owner, root string) error {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	if fixed.workerID != owner || fixed.acquisitionRoot != root {
		return fmt.Errorf("acquisition registration changed during execution binding")
	}
	var capture workerExecution
	prepare := func(scoped storage.Store) error {
		var err error
		capture, err = b.prepareExecutionForOwner(ctx, scoped, lease, rowID, generation, owner, root)
		return err
	}
	var err error
	if b.store == nil {
		// Store-less private captures remain valid when no session is referenced.
		err = prepare(nil)
	} else {
		err = b.store.WithTx(ctx, prepare)
	}
	if err != nil {
		return err
	}
	b.publishExecution(capture)
	return nil
}

func (b *daemonWorkerBackend) prepareExecutionForOwner(ctx context.Context, store storage.Store, lease *executor.TaskLease, rowID, generation, owner, root string) (workerExecution, error) {
	if err := lease.Run.Validate(); err != nil {
		return workerExecution{}, err
	}
	if lease.ExecutionID == "" {
		lease.ExecutionID = uuid.NewString()
	}
	binding := executor.LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: generation}}
	var spec map[string]any
	if len(lease.TaskSpec) > 0 {
		if err := json.Unmarshal(lease.TaskSpec, &spec); err != nil {
			return workerExecution{}, err
		}
	}
	contextSpec, _ := spec["context"].(map[string]any)
	extra, _ := contextSpec["extra"].(map[string]any)
	sessionID, _ := extra["work_session_id"].(string)
	if sessionID != "" {
		if store == nil {
			return workerExecution{}, errors.New("session binding requires a store")
		}
		metadata := map[string]string{"run_id": binding.Run.RunID, "run_attempt": fmt.Sprint(binding.Run.Attempt), "lease_execution_id": lease.ExecutionID, "lease_worker_id": owner, "lease_root": root, "lease_queue_row_id": rowID, "lease_id": worker.LeaseID(binding.Lease), "lease_generation": binding.Lease.Generation}
		var err error
		sessionID, err = service.BindWorkSessionExecution(ctx, store, sessionID, lease.TaskID, root, metadata)
		if err != nil {
			return workerExecution{}, err
		}
		extra["work_session_id"] = sessionID
		raw, err := json.Marshal(spec)
		if err != nil {
			return workerExecution{}, err
		}
		lease.TaskSpec = raw
	}
	if err := b.leaseStepError("bind", nil); err != nil {
		return workerExecution{}, err
	}
	return workerExecution{binding: binding, sessionID: sessionID, rowID: rowID, root: root, workerID: owner, storageRef: executor.LeaseRef{Token: rowID, Generation: generation}}, nil
}

func (b *daemonWorkerBackend) publishExecution(capture workerExecution) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.executions == nil {
		b.executions = map[string]workerExecution{}
	}
	b.executionBindingsRequired = true
	b.executions[capture.binding.ExecutionID] = capture
}

// executionTokenContext translates an authenticated opaque row reference to
// its captured task ID. Unknown references never fall back to a task-ID lookup.
func (b *daemonWorkerBackend) executionTokenContext(ctx context.Context, p daemonproto.WorkerExecutionBinding, token string) (context.Context, string, error) {
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	capture, known := b.executions[p.ExecutionID]
	b.mu.Unlock()
	if !known || p.Lease == nil || token != p.Lease.Token || capture.binding.Lease != *p.Lease {
		ref := executor.LeaseRef{Token: token}
		if p.Lease != nil {
			ref = *p.Lease
		}
		taskID := capture.binding.TaskID
		if taskID == "" {
			taskID, _ = fixed.leaser.LeaseTaskIdentity(ctx, ref)
		}
		return ctx, "", daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: p.ExecutionID, TaskID: taskID, Lease: ref, Reason: executor.LeaseLossRenewalUnavailable})
	}
	ctx, err := b.executionContext(ctx, p, capture.binding.TaskID)
	return ctx, capture.binding.TaskID, err
}

func (b *daemonWorkerBackend) executionContext(ctx context.Context, p daemonproto.WorkerExecutionBinding, taskID string) (context.Context, error) {
	fixed := b.requestBinding(ctx)
	if p.ExecutionID == "" && p.Lease == nil {
		b.mu.Lock()
		// Eviction must never reopen the legacy unbound reporting path.
		upgraded := b.executionBindingsRequired
		b.mu.Unlock()
		if upgraded {
			return ctx, daemonproto.LeaseLossError(executor.LeaseLoss{TaskID: taskID, Reason: executor.LeaseLossRenewalUnavailable})
		}
		return ctx, nil // Legacy lease-less administrative fixtures retain their existing contract.
	}
	binding := executor.LeaseBinding{ExecutionID: p.ExecutionID, TaskID: taskID}
	if p.Lease != nil {
		binding.Lease = *p.Lease
	}
	ctx = executor.WithLeaseBinding(ctx, binding)
	b.mu.Lock()
	capture, ok := b.executions[p.ExecutionID]
	owner, root := fixed.workerID, fixed.acquisitionRoot
	b.mu.Unlock()
	if p.Run != nil {
		binding.Run = *p.Run
	} else {
		binding.Run = capture.binding.Run
	}
	ctx = executor.WithLeaseBinding(ctx, binding)
	if !ok || !capture.binding.Equal(binding) || capture.workerID != owner || capture.root != root {
		return ctx, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: taskID, Lease: binding.Lease, Reason: executor.LeaseLossNotFound})
	}
	if capture.lost != "" {
		return ctx, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: taskID, Lease: binding.Lease, Reason: capture.lost})
	}
	if !capture.settled && ctx.Value(workerMutationKey{}) == nil {
		reason, err := fixed.leaser.CheckLeaseRef(ctx, capture.storageRef)
		if err != nil {
			var identity *sqlite.RunIdentityRequiredError
			if errors.As(err, &identity) {
				return ctx, encodeRenewalLoss("lease_loss", err)
			}
			return ctx, encodeRenewalLoss("lease_loss", &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: taskID, Lease: binding.Lease, Reason: executor.LeaseLossRenewalUnavailable}, Err: err})
		}
		if reason != "" {
			return ctx, daemonproto.LeaseLossError(executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: taskID, Lease: binding.Lease, Reason: reason})
		}
	}
	return ctx, nil
}
func (b *daemonWorkerBackend) handleLeaseLost(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	p, err := daemonproto.DecodeWorkerLeaseLostParams(params)
	if err != nil {
		return nil, err
	}
	canonicalLoss, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	loss := p.Loss
	if loss.ObservedAt.IsZero() {
		loss.ObservedAt = time.Now().UTC()
	}
	if loss.ExecutionID == "" || loss.TaskID == "" || loss.Lease.Token == "" || !daemonproto.ValidLeaseLossReason(loss.Reason) {
		return nil, workerProtocolError("INVALID_PARAMS", "unusable lease loss identity")
	}
	b.mu.Lock()
	capture, known := b.executions[loss.ExecutionID]
	root, owner := fixed.acquisitionRoot, fixed.workerID
	if known && (capture.binding.TaskID != loss.TaskID || capture.binding.Lease != loss.Lease || capture.root != root || capture.workerID != owner) {
		b.mu.Unlock()
		return nil, workerProtocolError("INVALID_PARAMS", "lease loss binding mismatch")
	}
	if b.processDrainDeclared && known && capture.settled && capture.terminalKind != "" {
		// One accepted terminal report wins over a late loss observation. Do not
		// replace its immutable drain receipt with a different loss digest.
		capture.lost = loss.Reason
		b.executions[loss.ExecutionID] = capture
		b.mu.Unlock()
		return nil, nil
	}
	if known {
		// Select and mark atomically; a concurrent settlement eviction must
		// not be undone by reinserting a stale snapshot.
		capture.lost = loss.Reason
		b.executions[loss.ExecutionID] = capture
	}
	b.mu.Unlock()
	err = b.store.WithTx(ctx, func(tx storage.Store) error {
		id := capture.sessionID
		if !known {
			for offset := 0; ; offset += 100 {
				sessions, err := tx.ListWorkSessions(ctx, storage.WorkSessionFilter{RepoRoot: root, TaskID: loss.TaskID, Limit: 100, Offset: offset})
				if err != nil {
					return err
				}
				for _, ws := range sessions {
					if ws.Metadata["lease_execution_id"] == loss.ExecutionID {
						if id != "" {
							return fmt.Errorf("ambiguous execution session")
						}
						id = ws.ID
						capture = workerExecution{binding: executor.LeaseBinding{TaskID: loss.TaskID, ExecutionID: loss.ExecutionID, Lease: loss.Lease}, sessionID: ws.ID, rowID: ws.Metadata["lease_queue_row_id"], root: root, workerID: owner, storageRef: executor.LeaseRef{Token: ws.Metadata["lease_queue_row_id"], Generation: loss.Lease.Generation}}
						if b.processDrainDeclared {
							// Copy the existing grant's identity; session metadata is
							// correlation and never a run/attempt mint or authority.
							run, err := fixed.leaser.ProcessDrainRunBinding(ctx, tx, capture.storageRef)
							if err != nil {
								return err
							}
							capture.binding.Run = run
						}
					}
				}
				if len(sessions) < 100 {
					break
				}
			}
			if id == "" {
				return errLeaseLostUnknownExecution
			}
		}
		bindingCtx := executor.WithLeaseBinding(ctx, capture.binding)
		held, err := b.retainProcessDrain(bindingCtx, tx, capture, p.ProcessDrain, processDrainDigest(canonicalLoss), true)
		if err != nil {
			return err
		}
		if held && id != "" {
			session, err := tx.GetWorkSession(ctx, id)
			if err != nil {
				return err
			}
			if session.Status != model.WorkSessionStatusActive {
				return nil
			}
		}
		if id == "" {
			return nil
		}

		status := model.WorkSessionStatusRevoked
		metadata := map[string]string{"lease_loss_reason": string(loss.Reason), "lease_loss_observed_at": timefmt.Format(loss.ObservedAt)}
		if loss.Reason == executor.LeaseLossCancelled {
			status = model.WorkSessionStatusCancelled
			metadata["terminal_reason"] = "cancelled"
		}
		return service.CloseWorkSessionExecution(ctx, tx, id, service.WorkSessionExecutionBinding{TaskID: loss.TaskID, Root: root, WorkerID: owner, ExecutionID: loss.ExecutionID, QueueRowID: capture.rowID, LeaseID: worker.LeaseID(loss.Lease), LeaseGeneration: loss.Lease.Generation}, status, metadata)
	})
	if err != nil {
		return nil, leaseLostFailure(ctx, err)
	}
	if known {
		b.mu.Lock()
		b.markExecutionSettledLocked(capture.binding)
		b.mu.Unlock()
	}
	return nil, nil
}

func (b *daemonWorkerBackend) heartbeatLosses(ctx context.Context) ([]executor.LeaseLoss, error) {
	fixed := b.requestBinding(ctx)
	return b.heartbeatLossesWithCheck(ctx, fixed.leaser.CheckLeaseRef)
}

func (b *daemonWorkerBackend) heartbeatLossesWithCheck(ctx context.Context, check func(context.Context, executor.LeaseRef) (executor.LeaseLossReason, error)) ([]executor.LeaseLoss, error) {
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	var captures []workerExecution
	for _, capture := range b.executions {
		if !capture.settled {
			captures = append(captures, capture)
		}
	}
	b.mu.Unlock()
	var losses []executor.LeaseLoss
	for _, capture := range captures {
		reason := capture.lost
		var checkErr error
		if reason == "" {
			reason, checkErr = check(ctx, capture.storageRef)
			if checkErr == nil && reason == "" {
				task, err := fixed.taskSvc.Get(ctx, capture.binding.TaskID)
				if err != nil && !errors.Is(err, model.ErrNotFound) {
					checkErr = err
				}
				if err == nil && task.ClaimedBy != "" && task.ClaimedBy != capture.workerID && (task.ClaimedBy != hostproto.RedispatchClaimant || capture.acknowledged) {
					reason = executor.LeaseLossOwnerMismatch
				}
			}
		}
		// Storage reads race terminal commits and confirmed loss cleanup. A
		// snapshot is not authority to revoke an execution that settled during
		// the read, nor to replace its explicit loss reason with not_found.
		b.mu.Lock()
		current, ok := b.executions[capture.binding.ExecutionID]
		if !ok || !current.binding.Equal(capture.binding) || current.settled || current.pendingMutations > 0 {
			b.mu.Unlock()
			continue
		}
		if current.lost != "" {
			reason, checkErr = current.lost, nil
		}
		if checkErr != nil {
			b.mu.Unlock()
			return nil, checkErr
		}
		if reason != "" {
			losses = append(losses, executor.LeaseLoss{ExecutionID: capture.binding.ExecutionID, TaskID: capture.binding.TaskID, Lease: capture.binding.Lease, Reason: reason, ObservedAt: time.Now().UTC()})
		}
		b.mu.Unlock()
	}
	return losses, nil
}
func (b *daemonWorkerBackend) settleExecution(ctx context.Context) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.markExecutionSettledLocked(binding)
}

// Retain recent terminal bindings for idempotent acknowledgments and late
// operation-specific cleanup. Older bindings fail closed as not_found; session cleanup can still
// authenticate against persisted metadata. Active and unconfirmed cleanup
// captures are never evicted.
const settledExecutionLimit = 256

// Caller holds b.mu. Each acquisition enters the FIFO only once.
func (b *daemonWorkerBackend) markExecutionSettledLocked(binding executor.LeaseBinding) {
	capture, ok := b.executions[binding.ExecutionID]
	if !ok || !capture.binding.Equal(binding) || capture.settled {
		return
	}
	capture.settled = true
	b.executions[binding.ExecutionID] = capture
	b.settledExecutions = append(b.settledExecutions, binding.ExecutionID)
	for len(b.settledExecutions) > settledExecutionLimit {
		id := b.settledExecutions[0]
		b.settledExecutions[0] = ""
		b.settledExecutions = b.settledExecutions[1:]
		delete(b.executions, id)
	}
}
func (b *daemonWorkerBackend) checkTaskOwner(ctx context.Context, id string) error {
	_, err := b.getOwnedTask(ctx, id)
	return err
}

// getOwnedTask checks ownership and retains the same snapshot for the caller.
// A missing task is left to the operation's existing not-found handling.
func (b *daemonWorkerBackend) getOwnedTask(ctx context.Context, id string) (*model.Task, error) {
	fixed := b.requestBinding(ctx)
	task, err := fixed.taskSvc.Get(ctx, id)
	if errors.Is(err, model.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		slog.Warn("worker storage unavailable", "phase", "task_owner_read")
		return nil, retainWorkerProtocolCause(daemonproto.Error("INTERNAL", "cannot read task ownership"), err)
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	b.mu.Lock()
	capture, known := b.executions[binding.ExecutionID]
	b.mu.Unlock()
	pendingSentinel := known && !capture.acknowledged && capture.binding.Equal(binding) && task.ClaimedBy == hostproto.RedispatchClaimant
	if task.ClaimedBy != "" && task.ClaimedBy != fixed.workerID && !pendingSentinel {
		return nil, workerOwnershipError(ctx, &service.TaskOwnerMismatch{TaskID: id}, id)
	}
	return task, nil
}

// leaseLostFailure classifies the single loss-report transaction failure. The
// loss is definite; only its recordability is classified. Store contention or a
// deadline is retryable, a custody/session conflict is a permanent refusal, a
// correlation miss is not-found, and anything else stays the catch-all INTERNAL.
// Every branch keeps the provider cause through retainMutationCause; a bare
// INTERNAL is never proof of store busy.
func leaseLostFailure(ctx context.Context, err error) error {
	if category := sqlite.RenewalStoreCategory(sqlite.NormalizeStoreTransientCause(ctx, err)); category != "" {
		return retainMutationCause(daemonproto.LeaseLossReportFailure("lease_loss", category), err)
	}
	switch {
	case errors.Is(err, storage.ErrProcessHoldFence),
		errors.Is(err, storage.ErrProcessHoldConflict),
		errors.Is(err, model.ErrConflict):
		return retainMutationCause(workerProtocolError(transport.ProtocolCodeConflict, "lease loss refused by conflicting custody"), err)
	case errors.Is(err, model.ErrForbidden):
		return retainMutationCause(workerProtocolError(transport.ProtocolCodeForbidden, "lease loss binding refused"), err)
	case errors.Is(err, errLeaseLostUnknownExecution):
		return retainMutationCause(workerProtocolError(transport.ProtocolCodeNotFound, "lease loss execution binding not found"), err)
	default:
		return retainMutationCause(workerProtocolError("INTERNAL", err.Error()), err)
	}
}
