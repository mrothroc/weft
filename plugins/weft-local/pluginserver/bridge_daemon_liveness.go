package pluginserver

// Worker liveness: the per-project pulse a worker daemon records at
// worker_register and on every worker_heartbeat, and the neutral
// worker_liveness read the host consults before reopening a task onto the task
// queue (which only a worker drains). Kept apart from the rest of the worker
// backend because it is a separate concern from leasing and reporting.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// workerPulseWriteTimeout bounds a single liveness-pulse write. The pulse is
// ADVISORY bookkeeping (a failed write is logged and the RPC still answers OK),
// so it must never be able to hang the caller: without a bound, a wedged store
// would block worker_register or every worker_heartbeat RPC indefinitely, and
// the heartbeat loop's own error handling can only run once the call returns.
const workerPulseWriteTimeout = 2 * time.Second

// pulseIfRegistered records this worker's liveness pulse, keyed by the root the
// request captured in its binding (the effective registered root, or the boot
// root for an unscoped registration), so register and heartbeat use the same
// root selection. Before worker_register there is no registered
// owner, only the placeholder identity: a heartbeat arriving then (e.g. after
// this plugin process restarted under a still-running worker) records nothing,
// which reads as an absent consumer and fails closed for dispatch rather than
// attributing a pulse to the placeholder.
func (b *daemonWorkerBackend) pulseIfRegistered(ctx context.Context) {
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	registered, projectRoot, workerID := b.registered, fixed.root, fixed.workerID
	b.mu.Unlock()

	switch {
	case !registered:
		slog.Debug("worker heartbeat before registration; skipping liveness pulse", "worker_id", workerID)
	case projectRoot == "":
		slog.Debug("worker has no project root; skipping liveness pulse", "worker_id", workerID)
	default:
		if err := b.recordPulse(ctx, projectRoot, workerID); err != nil {
			slog.Warn("failed to record worker liveness pulse", "project_root", projectRoot, "worker_id", workerID, "error", err)
		}
	}
}

// recordPulse writes one liveness pulse under a BOUNDED context derived from the
// request: the request's identity/cancellation is still honoured, but a wedged
// store cannot pin the handler past workerPulseWriteTimeout. Callers keep the
// warn-only contract — a returned error is logged and the RPC still succeeds.
func (b *daemonWorkerBackend) recordPulse(ctx context.Context, projectRoot, workerID string) error {
	pulseCtx, cancel := context.WithTimeout(ctx, workerPulseWriteTimeout)
	defer cancel()
	return b.caps.RecordWorkerPulse(pulseCtx, projectRoot, workerID)
}

// handleDeregister is the clean-shutdown counterpart to the pulse: a worker
// that drained and is stopping tells the plugin to clear its pulse, so the
// liveness read reports no consumer IMMEDIATELY rather than after the host's
// staleness threshold. It is keyed by (registered project root, registered
// worker id) so a worker that has already been replaced on a project cannot
// erase its successor's pulse.
//
// Unregistered (or a registered worker with no project root) is a NO-OP that
// still answers OK: there is no attributable pulse to clear, and shutdown must
// not fail over bookkeeping. A store failure is likewise logged rather than
// propagated, exactly like the heartbeat pulse — the host's staleness threshold
// remains the backstop.
func (b *daemonWorkerBackend) handleDeregister(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	registered, projectRoot, workerID := b.registered, fixed.root, fixed.workerID
	b.stopPeriodicWorktreePruneLocked()
	b.mu.Unlock()

	switch {
	case !registered:
		slog.Debug("worker deregister before registration; nothing to clear", "worker_id", workerID)
	case projectRoot == "":
		slog.Debug("worker has no project root; nothing to clear", "worker_id", workerID)
	default:
		if err := b.clearPulse(ctx, projectRoot, workerID); err != nil {
			slog.Warn("failed to clear worker liveness pulse on shutdown", "project_root", projectRoot, "worker_id", workerID, "error", err)
		}
	}
	return marshalWorkerResult(struct{}{})
}

// clearPulse deletes this worker's pulse under a BOUNDED context, for the same
// reason recordPulse bounds its write: the request's identity is honoured but a
// wedged store cannot pin the shutdown RPC past workerPulseWriteTimeout.
func (b *daemonWorkerBackend) clearPulse(ctx context.Context, projectRoot, workerID string) error {
	clearCtx, cancel := context.WithTimeout(ctx, workerPulseWriteTimeout)
	defer cancel()
	return b.caps.DeleteWorkerPulse(clearCtx, projectRoot, workerID)
}

// handleLiveness answers the neutral worker_liveness read: has any worker
// consumer recently pulsed for this project root? A project with no recorded
// pulse is reported as found=false — a valid answer the caller must be able to
// distinguish from a plugin failure, which surfaces as a protocol error
// instead. That distinction is what lets the host fail closed on "cannot tell"
// without conflating it with "nothing is draining this project".
func decodeWorkerLiveness(params json.RawMessage) (daemonproto.WorkerLivenessParams, error) {
	var p daemonproto.WorkerLivenessParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return p, err
	}
	if p.ProjectRoot == "" {
		return p, workerProtocolError("INVALID_PARAMS", "worker_liveness requires project_root")
	}
	return p, nil
}

func (b *daemonWorkerBackend) handleLiveness(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := decodeWorkerLiveness(params)
	if err != nil {
		return nil, err
	}
	rec, err := b.caps.ReadWorkerPulse(ctx, p.ProjectRoot)
	if err != nil {
		if errors.Is(err, sqlite.ErrWorkerLivenessNotFound) {
			return marshalWorkerResult(daemonproto.WorkerLivenessResult{ProjectRoot: p.ProjectRoot, Found: false})
		}
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	lastSeen := rec.LastSeen
	return marshalWorkerResult(daemonproto.WorkerLivenessResult{
		ProjectRoot: p.ProjectRoot,
		WorkerID:    rec.WorkerID,
		LastSeen:    &lastSeen,
		Found:       true,
	})
}
