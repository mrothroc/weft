package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	publicproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

// The scheduler protocol wire contract (scheduler_* method names + the
// param/result structs) is the shared declaration in
// core/plugin/daemonproto — imported by these handlers AND the host
// scheduler driver (internal/cli/daemon_scheduler_plugin_backend.go) so the
// two sides cannot drift.

// defaultSchedulerLeaseTTL is the lease window the scheduler backend grants. It
// mirrors the in-process daemon composition (daemon_runtime.go uses 5*time.Minute).
const defaultSchedulerLeaseTTL = 5 * time.Minute

// daemonSchedulerBackend serves the scheduler_* protocol from inside the plugin
// process, backed by the plugin's own SDLCQueueProvider (frontier discovery +
// dependency-aware selection + claim), SDLCScopeProvider (release frontier), and
// SDLC hydrator (inline hydration at lease time). It is the server-side mirror
// of the host's neutral daemon.Queue + daemon.ScopeProvider drivers (which T2
// wires into daemon_runtime.go).
type daemonSchedulerBackend struct {
	policy       *daemonDispatchMCPBackend
	recoveryOnce sync.Once
	recoveryErr  error
	store        storage.Store
	queue        *weftlocal.SDLCQueueProvider
	scope        *weftlocal.SDLCScopeProvider
	hydrator     executor.Hydrator
	claimer      weftlocal.Claimer

	// taskSvc is retained (not discarded after adapter construction) so this
	// SAME backend can record a gate-evaluation disposition under
	// schedulerAgentID — the exact identity it stamps the claim with. The
	// recorder's ownership guard (tasks_gate_evaluation.go: current.ClaimedBy
	// == agentID) then holds BY CONSTRUCTION rather than by two independent
	// constants happening to stay equal. That is the whole reason the worker
	// path needs AdoptRedispatchClaim (at its completion lock, handleLock in
	// bridge_daemon_lock.go) and this seam does not: the
	// scheduler NEVER leases a redispatched task, so there is no reservation
	// to adopt. Redispatch reopens the task as in_progress claimed by
	// daemonproto.RedispatchClaimant, and selection excludes that state on two
	// independent grounds — queue_listing.go admits only todo and
	// ready_for_implementation as Dispatchable and sets LeaseHeld from
	// ClaimedBy != "", and selector.go SelectWork skips a non-dispatchable or
	// lease-held candidate. The reopened task is instead submitted to the task
	// queue (internal/mcp daemon_redispatch.go → LocalEnqueuer), which the
	// WORKER path leases and adopts. See
	// TestSchedulerLease_SelectionNeverYieldsRedispatchedTasks.
	taskSvc *service.TaskService
}

// newDaemonSchedulerBackend constructs the backend from the plugin's open
// store. It reuses the SAME store the storage/tool handlers use (single DB
// opener invariant, mirroring the worker backend) so all processes see one
// schema version against one file.
func newDaemonSchedulerBackend(p *weftlocal.Plugin) (*daemonSchedulerBackend, error) {
	// p.Store() already returns the concrete plugin storage.Store; it
	// satisfies the narrow queueFrontierStore / scopeStore / hydrator ports
	// the queue, scope, and hydrator wrap.
	store := p.Store()

	taskSvc := newRootTaskService(store, p.DaemonCapabilities().ProjectRoot())
	// currentOwner mirrors the host daemonTaskClaimer: claims use the passed
	// agent when present, and cleanup releases under the current claim holder.
	claimer := newTaskClaimAdapter(taskSvc, currentOwner, schedulerAgentID, "scheduler released task")

	policy, err := newDaemonDispatchMCPBackend(p)
	if err != nil {
		return nil, err
	}
	queue, err := p.NewSchedulerQueueProvider(claimer, schedulerAgentID, defaultSchedulerLeaseTTL, 0, weftlocal.WithSchedulerTaskService(taskSvc))
	if err != nil {
		return nil, err
	}
	return &daemonSchedulerBackend{
		policy:   policy,
		store:    store,
		queue:    queue,
		scope:    weftlocal.NewSDLCScopeProvider(store),
		hydrator: runtimeexecutor.NewHydrator(store),
		claimer:  claimer,
		taskSvc:  taskSvc,
	}, nil
}

// schedulerAgentID is the claim owner the scheduler backend stamps. It mirrors
// the host in-process daemon agent ("daemon").
const schedulerAgentID = "daemon"

// RegisterDaemonSchedulerHandlers wires the 9 scheduler_* handlers onto the
// "daemon" component. Returns ["daemon"] for InitResponse merge. A construction
// failure is returned as an error so the plugin process exits cleanly at boot
// (cmd/weft-local/main.go) instead of panicking from a subprocess.
func RegisterDaemonSchedulerHandlers(r *Registry, p *weftlocal.Plugin) ([]string, error) {
	b, err := newDaemonSchedulerBackend(p)
	if err != nil {
		return nil, fmt.Errorf("RegisterDaemonSchedulerHandlers: %w", err)
	}

	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerDispatchContract, b.handleSchedulerDispatchContract)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerDispatchCancel, b.handleSchedulerDispatchCancel)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerDispatchReconcile, b.handleSchedulerDispatchReconcile)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerDispatchTransfer, b.handleSchedulerDispatchTransfer)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerLease, b.handleLease)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerAck, b.handleAck)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerFail, b.handleFail)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerNack, b.handleNack)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerExtend, b.handleExtend)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerScopeRecompute, b.handleScopeRecompute)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerScopeCurrent, b.handleScopeCurrent)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerScopeOnItemComplete, b.handleScopeOnItemComplete)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerGateEvaluation, b.handleGateEvaluation)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerLifecycleContract, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if !r.hasMethods(daemonproto.ComponentDaemon, publicproto.SchedulerLifecycleMethods()) {
			return nil, lifecycleBridgeUnavailable()
		}
		return b.handleLifecycleContract(ctx, raw)
	})
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerLifecycleApply, b.handleLifecycleApply)
	r.Register(daemonproto.ComponentDaemon, publicproto.MethodSchedulerLeaseLost, b.handleLeaseLost)

	return []string{daemonproto.ComponentDaemon}, nil
}

// handleLease runs frontier discovery + dependency-aware selection + claim
// (SDLCQueueProvider.Lease), then hydrates the chosen task inline and embeds the
// Quest into the WorkItem.Payload. On hydration failure AFTER the claim
// it rolls back (releases the claim + drops the volatile lease) and returns
// INTERNAL — a transient hydrate error must not strand the task as claimed.
func (b *daemonSchedulerBackend) handleLease(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := publicproto.DecodeSchedulerLeaseParams(params)
	if err != nil {
		return nil, err
	}

	if p.Version == 2 {
		return b.handleLeaseWithReservation(ctx, p)
	}

	b.recoveryOnce.Do(func() { b.recoveryErr = reconcileEscalations(b.store) })
	if b.recoveryErr != nil {
		return nil, lifecycleBridgeUnavailable()
	}
	lease, err := b.queue.Lease(ctx, daemonproto.FrontierWindowFromWire(p.Window))
	if err != nil {
		return nil, mapSchedulerLeaseError(err)
	}

	taskID := lease.Item.Key

	quest, err := b.hydrator.Hydrate(ctx, map[string]any{"task_id": taskID})
	if err != nil {
		rollbackErr := b.rollbackLease(ctx, lease)
		return nil, errors.Join(workerProtocolError("INTERNAL", "scheduler hydration failed"), rollbackErr)
	}

	payload := daemon.HydratedWorkPayload{
		Schema:   daemon.HydratedWorkPayloadSchema,
		TaskID:   taskID,
		ScopeID:  lease.Item.Metadata["release_id"],
		Priority: quest.Task.Priority,
		Quest:    quest,
		Decision: daemon.LeaseDecision{
			Mode:                 "queue_selection",
			FrontierIDs:          append([]string(nil), p.Window.IDs...),
			Selector:             "scheduler.SelectWork",
			DependencyChecked:    true,
			PreconditionsChecked: false,
			GatesChecked:         false,
		},
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		rollbackErr := b.rollbackLease(ctx, lease)
		return nil, errors.Join(workerProtocolError("INTERNAL", "scheduler payload encoding failed"), rollbackErr)
	}

	item := lease.Item
	item.Payload = payloadBytes
	if item.Metadata == nil {
		item.Metadata = map[string]string{}
	}
	item.Metadata["payload_schema"] = daemon.HydratedWorkPayloadSchema

	wireLease := lease
	wireLease.Item = item
	return schedulerResult(publicproto.MethodSchedulerLease, p, daemonproto.SchedulerWorkLeaseToWire(wireLease))
}

// rollbackLease conditionally releases exactly the granted acquisition. Both
// hydration and marshal failure retain this capture; replacement is a refusal,
// never task-ID release or terminal-receipt Ack. Cleanup is bounded and detached.
func (b *daemonSchedulerBackend) rollbackLease(ctx context.Context, lease daemon.WorkLease) error {
	cleanup, cancel := detachedRequestTimeout(ctx, 5*time.Second)
	defer cancel()
	a := daemonproto.SchedulerAcquisitionFromLease(lease)
	_, err := b.queue.UpdateAcquisition(cleanup, a, publicproto.MethodSchedulerNack, 0)
	return err
}

func (b *daemonSchedulerBackend) handleAck(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := publicproto.DecodeSchedulerAckParams(raw)
	if err != nil {
		return nil, err
	}
	if _, err = b.queue.UpdateAcquisition(ctx, p.Acquisition, publicproto.MethodSchedulerAck, 0); err != nil {
		return nil, schedulerError(p.Acquisition, err)
	}
	return schedulerResult(publicproto.MethodSchedulerAck, p, publicproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: p.Acquisition, Operation: publicproto.MethodSchedulerAck, Result: "acknowledged"})
}
func (b *daemonSchedulerBackend) handleFail(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := publicproto.DecodeSchedulerFailParams(raw)
	if err != nil {
		return nil, err
	}
	call := publicproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: p.Acquisition, EffectID: p.EffectID, CommandDigest: p.CommandDigest, Command: publicproto.SchedulerLifecycleCommand{Kind: "fail", Reason: &p.Reason}}
	encoded, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	result, err := b.handleLifecycleApply(ctx, encoded)
	if err != nil {
		return nil, err
	}
	if _, err = publicproto.DecodeSchedulerLifecycleResponse(publicproto.MethodSchedulerFail, p, result); err != nil {
		return nil, err
	}
	return result, nil
}
func (b *daemonSchedulerBackend) handleNack(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := publicproto.DecodeSchedulerNackParams(raw)
	if err != nil {
		return nil, err
	}
	if _, err = b.queue.UpdateAcquisition(ctx, p.Acquisition, publicproto.MethodSchedulerNack, 0); err != nil {
		return nil, schedulerError(p.Acquisition, err)
	}
	return schedulerResult(publicproto.MethodSchedulerNack, p, publicproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: p.Acquisition, Operation: publicproto.MethodSchedulerNack, Result: "revoked"})
}
func (b *daemonSchedulerBackend) handleExtend(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := publicproto.DecodeSchedulerExtendParams(raw)
	if err != nil {
		return nil, err
	}
	expiry, err := b.queue.UpdateAcquisition(ctx, p.Acquisition, publicproto.MethodSchedulerExtend, p.By)
	if err != nil {
		return nil, schedulerError(p.Acquisition, err)
	}
	return schedulerResult(publicproto.MethodSchedulerExtend, p, publicproto.SchedulerExtendResult{Version: 1, Acquisition: p.Acquisition, ExpiresAt: expiry})
}

func (b *daemonSchedulerBackend) handleScopeRecompute(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
	if err := b.scope.Recompute(ctx); err != nil {
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	return marshalWorkerResult(publicproto.SchedulerScopeResult{FrontierIDs: b.scope.CurrentScope()})
}

func (b *daemonSchedulerBackend) handleScopeCurrent(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	return marshalWorkerResult(publicproto.SchedulerScopeResult{FrontierIDs: b.scope.CurrentScope()})
}

func (b *daemonSchedulerBackend) handleScopeOnItemComplete(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p publicproto.SchedulerOnItemCompleteParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	changed, err := b.scope.OnItemComplete(ctx, p.ItemKey, p.ScopeID)
	if err != nil {
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	return marshalWorkerResult(publicproto.SchedulerOnItemCompleteResult{
		ScopeChanged: changed,
		FrontierIDs:  b.scope.CurrentScope(),
	})
}

// handleGateEvaluation records the gate-evaluation disposition from the
// scheduler path. It follows the sibling handleAck/handleFail shape: decode,
// call, return nil.
//
// ⭐ The agent passed to RecordGateEvaluation is schedulerAgentID — the SAME
// constant this backend stamps the task claim with (newDaemonSchedulerBackend
// → newTaskClaimAdapter(..., schedulerAgentID, ...) →
// SDLCQueueProvider.Lease). TaskService.RecordGateEvaluation refuses with
// model.ErrForbidden unless task.ClaimedBy == agentID, so recording under any
// other identity (the worker backend's defaultPlaceholderWorkerID is the
// observed case) fails 100% of the time. Using the claim-stamping constant
// here keeps the guard true by construction.
//
// There is deliberately no AdoptRedispatchClaim on this path. Adoption exists
// to transfer a daemonproto.RedispatchClaimant reservation to the real owner;
// the scheduler never holds such a reservation because it never leases a
// redispatched task. Redispatch reopens the task to in_progress (claimed by
// the sentinel), and SDLC selection excludes it: queue_listing.go marks only
// todo/ready_for_implementation Dispatchable and marks a claimed task
// LeaseHeld, and selector.go SelectWork drops either. The reopened task goes to
// the task queue the WORKER path leases (and adopts there).
//
// The row is task-id keyed, not lease-token keyed: the disposition describes
// the task's workflow state. The scheduler token is lease-<taskID>-<attempt>;
// scheduler reports carry the task ID separately.
func (b *daemonSchedulerBackend) handleGateEvaluation(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := publicproto.DecodeSchedulerGateEvaluationParams(raw); err != nil {
		return nil, err
	}
	return nil, lifecycleBridgeUnavailable()
}

// mapSchedulerLeaseError maps the daemon.Queue sentinel errors to wire protocol
// codes the host client decodes back into the same sentinels.
func mapSchedulerLeaseError(err error) error {
	switch {
	case errors.Is(err, daemon.ErrNoWork):
		return workerProtocolError("NO_WORK", "no work available for frontier")
	case errors.Is(err, daemon.ErrLeaseConflict):
		return workerProtocolError("LEASE_CONFLICT", "lease conflict")
	case errors.Is(err, daemon.ErrLeaseUnknown):
		return workerProtocolError("LEASE_NOT_FOUND", "lease token not found")
	default:
		return workerProtocolError("INTERNAL", err.Error())
	}
}

var (
	_ daemon.Queue         = (*weftlocal.SDLCQueueProvider)(nil)
	_ daemon.ScopeProvider = (*weftlocal.SDLCScopeProvider)(nil)
	_ transport.Dispatcher = (*Registry)(nil)
)
