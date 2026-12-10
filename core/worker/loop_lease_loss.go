package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

type leaseHandleKey struct{}
type leaseRuns struct {
	mu         sync.Mutex
	handles    map[string]*LeaseHandle
	deliveries map[string]deliveryLedgerEntry
	cleanup    sync.WaitGroup
	wake       chan struct{}
	cadence    time.Duration
	pumps      map[*LeaseHandle]*renewalEventPump
}

// LeaseLossObserver receives an authenticated ref; publication must redact it.
// Configure before Run. It may run concurrently and must return promptly.
type LeaseLossObserver func(executor.LeaseLoss, string)

func (w *WorkerLoop) SetLeaseLossObserver(observer LeaseLossObserver) { w.leaseLossObserver = observer }

// LeaseID is a public, non-secret fingerprint of an opaque reference.
func LeaseID(ref executor.LeaseRef) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%d:%s", len(ref.Token), ref.Token, len(ref.Generation), ref.Generation)))
	return hex.EncodeToString(sum[:])
}

func (w *WorkerLoop) captureExecution(parent context.Context, lease *executor.TaskLease, release func()) (*executor.TaskLease, *LeaseHandle, error) {
	if lease != nil && lease.Run.Placement != "pool" {
		return nil, nil, w.refuseRunAdmission(parent, lease, release, executor.ErrInvalidRunBinding)
	}
	parent = executor.CaptureProcessDrainContext(parent, w.reporter)
	copy, handle, err := captureRunExecution(parent, lease, release, nil, false, func(parent context.Context, loss executor.LeaseLoss) { w.publishLoss(parent, loss) })
	if err != nil {
		return nil, nil, w.refuseRunAdmission(parent, lease, nil, err)
	}
	handle.runs = w.runs
	w.runs.mu.Lock()
	w.runs.handles[handle.binding.ExecutionID] = handle
	w.runs.mu.Unlock()
	return copy, handle, nil
}
func (w *WorkerLoop) retireExecution(handle *LeaseHandle) {
	retireRunExecution(handle)
	w.runs.mu.Lock()
	if w.runs.handles[handle.binding.ExecutionID] == handle {
		delete(w.runs.handles, handle.binding.ExecutionID)
	}
	w.runs.mu.Unlock()
}
func (w *WorkerLoop) snapshotHandles() []*LeaseHandle {
	w.runs.mu.Lock()
	defer w.runs.mu.Unlock()
	out := make([]*LeaseHandle, 0, len(w.runs.handles))
	for _, h := range w.runs.handles {
		out = append(out, h)
	}
	return out
}
func (w *WorkerLoop) refuseHeartbeat(cause error) {
	for _, h := range w.snapshotHandles() {
		// Settling still holds authority until its terminal report is confirmed.
		// Lose owns idempotence for lost and retired acquisitions.
		h.Lose(executor.LeaseLossHeartbeatRefused, cause)
	}
	select {
	case w.reregister <- struct{}{}:
	default:
	}
}
func (w *WorkerLoop) consumeHeartbeat(response HeartbeatResponse, err error) {
	if err != nil || !response.OK {
		w.refuseHeartbeat(err)
		return
	}
	for _, loss := range response.LostLeases {
		if loss.ExecutionID == "" || loss.Lease.Token == "" || !validLossReason(loss.Reason) {
			w.refuseHeartbeat(errors.New("unusable heartbeat lease loss"))
			return
		}
		w.runs.mu.Lock()
		h := w.runs.handles[loss.ExecutionID]
		w.runs.mu.Unlock()
		if h == nil {
			continue
		} // A late notification cannot revoke a replacement.
		if loss.TaskID != h.binding.TaskID || loss.Lease != h.binding.Lease {
			w.refuseHeartbeat(errors.New("heartbeat loss identity mismatch"))
			return
		}
		h.Lose(loss.Reason, nil)
	}
}
func validLossReason(reason executor.LeaseLossReason) bool {
	switch reason {
	case executor.LeaseLossOwnerMismatch, executor.LeaseLossExpired, executor.LeaseLossNotFound, executor.LeaseLossRenewalRefused, executor.LeaseLossRenewalUnavailable, executor.LeaseLossHeartbeatRefused, executor.LeaseLossCancelled:
		return true
	}
	return false
}
func (w *WorkerLoop) publishLoss(parent context.Context, loss executor.LeaseLoss) {
	select {
	case w.runs.wake <- struct{}{}:
	default:
	}
	slog.Warn("worker lease revoked", "task_id", loss.TaskID, "execution_id", loss.ExecutionID, "lease_id", LeaseID(loss.Lease), "lease_generation", loss.Lease.Generation, "reason", loss.Reason)
	_ = publishRunLoss(parent, w.reporter, w.leaseLossObserver, loss, runLossPublication{launch: func() func() {
		w.runs.cleanup.Add(1)
		return w.runs.cleanup.Done
	}})
}
func (w *WorkerLoop) waitPoll(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-w.runs.wake:
		return true
	case <-timer.C:
		return true
	}
}

func (w *WorkerLoop) executionLoop(handle *LeaseHandle) *WorkerLoop {
	scoped := *w
	scoped.checkpointProvisioner = w.provisioner
	r := w.runOnceExecutor()
	provider, workspace := scopeRunWorkspace(w.provisioner, handle)
	// Saved-checkpoint compatibility keeps its existing result policy; it
	// does not imply a fresh invocation or restoration of event history.
	d, err := bindRunReporting(r.config, handle, provider, 1, "observational")
	if err != nil {
		handle.Lose(executor.LeaseLossCancelled, err)
		// Failed setup must not expose the original capabilities through the copy.
		scoped.reporter = guardTaskSource(w.reporter, handle)
		scoped.provisioner = guardProvisioner(provider, handle)
		scoped.engineFactory = func(string) (executor.RuntimeEngine, error) { return nil, handle.Check() }
		scoped.gateRunner = guardedGates{w.gateRunner, handle}
		if w.checkpointStore != nil {
			scoped.checkpointStore = guardCheckpoints(w.checkpointStore, handle)
		}
		if w.taskLocker != nil {
			scoped.taskLocker = guardedTaskLocker{w.taskLocker, handle}
		}
		if w.workspaceDehydrator != nil {
			scoped.workspaceDehydrator = guardedWorkspaceDehydrator{w.workspaceDehydrator, handle}
		}
		if w.workspaceRehydrator != nil {
			scoped.workspaceRehydrator = guardedWorkspaceRehydrator{w.workspaceRehydrator, handle}
		}
		scoped.workflowRunner = nil
		return &scoped
	}
	scoped.leaseWorkspace = workspace
	scoped.reporter, scoped.provisioner, scoped.checkpointStore = d.source, d.provisioner, d.checkpoints
	scoped.engineFactory = guardRunEngineFactory(w.engineFactory, handle, d.session)
	scoped.gateRunner = newGuardedRunGates(w.gateRunner, handle, d.session)
	if w.taskLocker != nil {
		scoped.taskLocker = guardedTaskLocker{w.taskLocker, handle}
	}
	if w.workspaceDehydrator != nil {
		scoped.workspaceDehydrator = guardedWorkspaceDehydrator{w.workspaceDehydrator, handle}
	}
	if w.workspaceRehydrator != nil {
		scoped.workspaceRehydrator = guardedWorkspaceRehydrator{w.workspaceRehydrator, handle}
	}
	if w.workflowRunner != nil {
		workflow := *w.workflowRunner
		_, workflow.managedWorkspace = w.provisioner.(executor.LeaseWorkspaceProvisioner)
		workflow.workspaceRecovery = executor.NewWorkspaceRecoveryState(d.checkpoints != nil)
		workflow.reporter, workflow.engineFactory, workflow.provisioner = d.source, scoped.engineFactory, d.provisioner
		workflow.gateRunner, workflow.checkpointStore = scoped.gateRunner, d.checkpoints
		workflow.workspaceDehydrator = scoped.workspaceDehydrator
		if workflow.dehydrator != nil {
			workflow.dehydrator = guardedDehydrator{workflow.dehydrator, handle}
		}
		scoped.workflowRunner = &workflow
	}
	return &scoped
}

func (w *WorkerLoop) runTask(ctx context.Context, lease *executor.TaskLease) error {
	if err := checkProcessGroupAdmission(execproc.ProcessGroupsSupported()); err != nil {
		return err
	}
	handle, ok := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
	if !ok {
		var err error
		lease, handle, err = w.captureExecution(ctx, lease, nil)
		if err != nil {
			return err
		}
		defer w.retireExecution(handle)
	}
	w.runs.mu.Lock()
	cadence := w.runs.cadence
	w.runs.mu.Unlock()
	expectation := "observational"
	if _, managed := w.provisioner.(executor.LeaseWorkspaceProvisioner); managed {
		expectation = "workspace_result"
	}
	ctx = handle.Context()
	observation, err := w.runOnceExecutor().RunOnce(ctx, RunInput{Lease: *lease, Authority: w.leaser, RenewalCadence: cadence, NextSequence: 1, ResultExpectation: expectation, handle: handle})
	if err != nil && observation.Mode == "" {
		// Bootstrap refusals retain the provider/method diagnostic, as before
		// migration; outcome resolution applies after an admitted body.
		return err
	}
	err = executor.ResolveRunOutcome(ctx, err)
	var refusal *executor.TerminalReportError
	var handled *executor.HandledRunError
	switch {
	case err == nil:
		slog.Info("task completed", "task_id", lease.TaskID)
	case errors.As(err, &refusal):
		// The public Run boundary logs refusal and applies the hook.
	case errors.As(err, &handled):
		slog.Error("task outcome handled", "task_id", lease.TaskID, "error", err)
	case errors.Is(err, executor.ErrExecutionTimeout):
		slog.Error("task execution timed out", "task_id", lease.TaskID, "reason", executor.ExecutionTimeoutReason, "error", err)
	default:
		slog.Error("runtime error", "task_id", lease.TaskID, "error", err)
	}
	return err
}

func checkProcessGroupAdmission(supported bool) error {
	if !supported {
		return errors.New("worker refuses execution: process-group cancellation is unavailable on this platform")
	}
	return nil
}
