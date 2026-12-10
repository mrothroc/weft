package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// The task-id-keyed lifecycle protocol wire contract (task_*/work_session_*
// method names + param/result structs) is the shared declaration in
// internal/daemon/daemonproto — imported by these handlers AND the host
// neutral driver (internal/cli/daemon_lifecycle_plugin_backend.go) so the two
// sides cannot drift. The methods are DISTINCT from the lease-token-keyed
// scheduler_* methods served by bridge_daemon_scheduler.go — e.g.
// scheduler_fail is lease-token keyed, task_fail is task-id keyed; the
// task_*/work_session_* prefixes signal the key type and avoid silently
// shadowing the scheduler_* handlers in the registry.

// lifecycleAgentID is the audit identity the lifecycle handlers stamp on
// gate-enforcing TaskService transitions and work-session rows. It mirrors the
// host in-process daemon agent ("daemon") from internal/cli/daemon_runtime.go.
const lifecycleAgentID = "daemon"

// workSessionAgentSuffix matches the WorkSessionAgentWorker contract the
// in-process daemon path used (internal/cli/daemon_runtime.go
// daemonBeginWorkSession stamped agentID "daemon:worker").
const workSessionAgentSuffix = ":worker"

// daemonLifecycleBackend serves the task-id-keyed scheduler lifecycle protocol
// from inside the plugin process, backed by the plugin's own gate-enforcing
// service.TaskService, service.WorkSessionService, and lazy daemon escalation
// store. It is the server-side mirror of internal/cli's in-process daemon
// lifecycle adapters (daemonTaskClaimer.Release, daemonTaskUpdater,
// daemonEscalationCreator, daemonTimedOutTaskLister, daemonBegin/EndWorkSession)
// — the host's neutral pluginLifecycleBackend (T1d) becomes a thin client of
// these handlers so daemon_runtime.go can drop its in-process plugin imports
// (T2b).
//
// EVERY transition routes through service.TaskService (gate-enforcing) — never
// raw storage.update_lifecycle — preserving owner/status/worklog/gate/escalation
// logic across the wire exactly as the in-process path did.
type daemonLifecycleBackend struct {
	projectRoot  string
	store        storage.Store
	taskSvc      *service.TaskService
	taskStore    storage.TaskStore
	workSessions *service.WorkSessionService
	escCreator   *workerEscalationCreator
}

// newDaemonLifecycleBackend constructs the backend from the plugin's open store.
// It reuses the SAME store (single DB opener invariant) the other daemon
// backends use so all processes see one schema version against one file. The
// daemon escalation store (.weft/daemon.db) is opened LAZILY on first
// task_create_escalation (escalation is rare; mirrors the worker bridge).
func newDaemonLifecycleBackend(p *weftlocal.Plugin) (*daemonLifecycleBackend, error) {
	store := p.Store()
	taskStore := store
	wsStore := store

	taskSvc := newRootTaskService(store, p.DaemonCapabilities().ProjectRoot())
	return &daemonLifecycleBackend{
		store:        store,
		projectRoot:  p.DaemonCapabilities().ProjectRoot(),
		taskSvc:      taskSvc,
		taskStore:    taskStore,
		workSessions: service.NewWorkSessionService(wsStore),
		// Its own lazy escalation creator instance against the project root.
		// The escalation store is WAL + busy_timeout(5000) + MaxOpenConns(1),
		// so a second opener of .weft/daemon.db alongside the worker bridge's
		// is safe; keeping a separate instance avoids cross-wiring the two
		// independent Register paths.
		escCreator: &workerEscalationCreator{root: p.DaemonCapabilities().ProjectRoot()},
	}, nil
}

// RegisterDaemonLifecycleHandlers wires the task-id-keyed lifecycle handlers
// onto the "daemon" component, extending the already-advertised daemon component
// (alongside daemon.enqueue, worker_*, scheduler_*, daemon_lock). Returns
// ["daemon"] for InitResponse merge. A construction failure is returned as an
// error so the plugin process exits cleanly at boot (cmd/weft-local/main.go)
// instead of panicking from a subprocess, consistent with
// RegisterDaemonSchedulerHandlers.
func RegisterDaemonLifecycleHandlers(r *Registry, p *weftlocal.Plugin) ([]string, error) {
	b, err := newDaemonLifecycleBackend(p)
	if err != nil {
		return nil, fmt.Errorf("RegisterDaemonLifecycleHandlers: %w", err)
	}

	return registerDaemonMethods(r, []daemonMethod{
		{daemonproto.MethodTaskReleaseClaim, b.handleReleaseClaim},
		{daemonproto.MethodTaskComplete, b.handleComplete},
		{daemonproto.MethodTaskFail, b.handleFail},
		{daemonproto.MethodTaskPause, b.handlePause},
		{daemonproto.MethodTaskLogProgress, b.handleLogProgress},
		{daemonproto.MethodLifecycleWorkflowState, b.handleWorkflowState},
		{daemonproto.MethodTaskCreateEscalation, b.handleCreateEscalation},
		{daemonproto.MethodTaskListTimedOut, b.handleListTimedOut},
		{daemonproto.MethodWorkSessionBegin, b.handleWorkSessionBegin},
		{daemonproto.MethodWorkSessionEnd, b.handleWorkSessionEnd},
	}), nil
}

// handleReleaseClaim reconciles only scheduler-owned recorded work. Unlike the
// shared claim adapter it never impersonates a worker's current ownership.
func (b *daemonLifecycleBackend) handleReleaseClaim(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeTaskIDParams(params)
	if err != nil {
		return nil, err
	}
	if b.store == nil {
		return nil, workerProtocolError("INTERNAL", "scheduler recovery store unavailable")
	}
	if port, ok := b.store.(storage.SchedulerLifecycleStore); ok {
		handled, err := port.RecoverSchedulerTask(ctx, p.TaskID, time.Now, func(tx storage.Store) error {
			task, e := tx.GetTask(ctx, p.TaskID)
			if e != nil {
				return e
			}
			decision, e := weftlocal.ClassifySchedulerTask(task, lifecycleAgentID)
			if e != nil {
				return e
			}
			if !decision.Release {
				return nil
			}
			_, e = newRootTaskService(tx, b.projectRoot).InTransaction(tx).ReleaseAudited(ctx, p.TaskID, lifecycleAgentID, "expired scheduler claim returned for retry")
			return e
		})
		if err != nil {
			return nil, lifecycleBridgeError(err)
		}
		if handled {
			return nil, nil
		}
	}
	if err := b.store.WithTx(ctx, func(tx storage.Store) error {
		held, err := sqlite.SchedulerExecutionHeld(ctx, tx, p.TaskID)
		if err != nil {
			return err
		}
		task, err := tx.GetTask(ctx, p.TaskID)
		if err != nil {
			return err
		}
		decision, err := weftlocal.ClassifySchedulerTask(task, lifecycleAgentID)
		if err != nil {
			return err
		}
		if !decision.Release {
			return nil
		}
		if held {
			return fmt.Errorf("scheduler recovery deferred: task has another execution hold")
		}
		_, err = newRootTaskService(tx, b.projectRoot).InTransaction(tx).TransitionTaskAndClearClaim(ctx, p.TaskID, service.TaskClearClaimCommand{Status: model.TaskStatusTodo, ExpectedUpdatedAt: &task.UpdatedAt, ChangedBy: lifecycleAgentID, Reason: "scheduler claim returned for retry"})
		return err
	}); err != nil {
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	return nil, nil
}

// handleComplete marks the task completed via the gate-enforcing TaskService. A
// gate failure surfaces as a protocol error (the transition is blocked), exactly
// as the in-process path would error — proving the wire path does NOT bypass
// gate evaluation.
func (b *daemonLifecycleBackend) handleComplete(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := daemonproto.DecodeTaskCompleteParams(raw); err != nil {
		return nil, err
	}
	return nil, lifecycleBridgeUnavailable()
}

func (b *daemonLifecycleBackend) handleFail(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := daemonproto.DecodeTaskFailParams(raw); err != nil {
		return nil, err
	}
	return nil, lifecycleBridgeUnavailable()
}

func (b *daemonLifecycleBackend) handlePause(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := daemonproto.DecodeTaskIDParams(raw); err != nil {
		return nil, err
	}
	return nil, lifecycleBridgeUnavailable()
}

func (b *daemonLifecycleBackend) handleLogProgress(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := daemonproto.DecodeTaskLogProgressParams(raw); err != nil {
		return nil, err
	}
	return nil, lifecycleBridgeUnavailable()
}

func (b *daemonLifecycleBackend) handleCreateEscalation(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := daemonproto.DecodeTaskCreateEscalationParams(raw); err != nil {
		return nil, err
	}
	return nil, lifecycleBridgeUnavailable()
}

func (b *daemonLifecycleBackend) handleListTimedOut(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.TaskListTimedOutParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	cutoff := p.ClaimedBefore.UTC()
	ids := []string{}
	for _, status := range weftlocal.SchedulerClaimWorkStatuses() {
		tasks, err := b.taskStore.ListTasks(ctx, storage.TaskFilter{Status: status, ClaimedBefore: &cutoff})
		if err != nil {
			return nil, workerProtocolError("INTERNAL", err.Error())
		}
		for i := range tasks {
			task := &tasks[i]
			if task.ClaimedBy != lifecycleAgentID || task.ClaimedAt == nil || !task.ClaimedAt.Before(cutoff) {
				continue
			}
			decision, err := weftlocal.ClassifySchedulerTask(task, lifecycleAgentID)
			if err == nil && decision.Release {
				ids = append(ids, task.ID)
			}
		}
	}
	return marshalWorkerResult(daemonproto.TaskListTimedOutResult{TaskIDs: ids})
}

// handleWorkSessionBegin opens (or resumes) a persistent work session via the
// idempotent WorkSessionService.BeginOrResume — retry-safe over the wire, unlike
// a raw store.BeginWorkSession which would create duplicate active rows on
// transport retry. The agent identity ("daemon:worker") + ExecutionSource
// ("daemon.worker") + metadata{executor} mirror the in-process
// daemonBeginWorkSession.
func (b *daemonLifecycleBackend) handleWorkSessionBegin(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeWorkSessionBeginParams(params)
	if err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "work_session_begin requires task_id")
	}
	switch p.ExecutionSource {
	case "enqueue", "redispatch", "daemon.enqueue", "daemon.redispatch":
		pe := daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "dispatch session reservation is required", daemonproto.ErrorKindLifecycleRequired)
		pe.Details["replacement_method"] = daemonproto.MethodWorkSessionReserve
		return nil, pe
	}
	agentID := p.AgentID
	executionSource := p.ExecutionSource
	metadata := p.Metadata
	if agentID == "" {
		agentID = lifecycleAgentID + workSessionAgentSuffix
		executionSource = "daemon.worker"
		metadata = map[string]string{"executor": p.ExecutorName}
	} else {
		if executionSource == "" {
			executionSource = "daemon.mcp"
		}
		if metadata == nil {
			metadata = map[string]string{"executor": p.ExecutorName}
		}
	}
	sess, resumed, err := b.workSessions.BeginOrResume(ctx, model.BeginWorkSession{
		AgentID:         agentID,
		TaskID:          p.TaskID,
		ReleaseID:       p.ReleaseID,
		RepoRoot:        p.RepoRoot,
		ExecutionSource: executionSource,
		Metadata:        metadata,
	})
	if err != nil {
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	return marshalWorkerResult(daemonproto.WorkSessionBeginResult{SessionID: sess.ID, Resumed: &resumed})
}

// handleWorkSessionEnd closes a persistent work session, mirroring the
// in-process daemonEndWorkSession. An empty session_id is a benign no-op.
func (b *daemonLifecycleBackend) handleWorkSessionEnd(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeWorkSessionEndParams(params)
	if err != nil {
		return nil, err
	}
	if p.SessionID == "" {
		return nil, nil
	}
	if _, err := b.workSessions.End(ctx, p.SessionID, model.WorkSessionStatus(p.Status)); err != nil {
		return nil, workerProtocolError("INTERNAL", err.Error())
	}
	return nil, nil
}
