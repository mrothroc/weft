package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"

	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	daemonevent "wefthq.dev/weft/internal/daemon/event"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	daemonscheduler "wefthq.dev/weft/internal/daemon/scheduler"
	daemonsession "wefthq.dev/weft/internal/daemon/session"
	"wefthq.dev/weft/internal/plugin"
)

// pluginLifecycleBackend is the neutral scheduler lifecycle driver. Holder
// effects carry the immutable acquisition through scheduler_lifecycle_apply;
// daemonproto owns both endpoints' decoding and core/plugin/transport owns framing.
// Task-ID release remains the provider-owned timeout recovery operation. It
// cannot borrow a current scheduler or interactive holder's authority.
//
// Queue leasing owns claim admission. This backend supplies lifecycle effects,
// the composite escalation command, timeout discovery and session attachment;
// domain policy remains inside the active provider.
type pluginLifecycleBackend struct {
	router *plugin.ComponentRouter
}

// newPluginLifecycleBackend constructs the lifecycle driver. The returned value
// satisfies scheduler.TaskClaimReleaser, event.TaskUpdater,
// event.EscalationCreator, and session.TaskLister; it (and the work-session
// funcs below) are passed into the neutral protocol ports.
func newPluginLifecycleBackend(router *plugin.ComponentRouter) *pluginLifecycleBackend {
	return &pluginLifecycleBackend{router: router}
}

// --- scheduler.TaskClaimReleaser ---

func (b *pluginLifecycleBackend) Release(ctx context.Context, taskID string) error {
	if err := b.router.ValidateBindings("scheduler release"); err != nil {
		return err
	}
	if w, ok := queuecontract.AcquisitionFromContext(ctx); ok {
		if w.Item.Key != taskID {
			return daemonproto.ErrorWithKind("CONFLICT", "scheduler task mismatch", daemonproto.ErrorKindLifecycleRequired)
		}
		return b.route(ctx, daemonproto.MethodSchedulerNack, daemonproto.SchedulerNackParams{Version: 1, Acquisition: hostproto.SchedulerAcquisitionFromLease(w), Reason: "dispatch compensation"}, nil)
	}
	return b.route(ctx, daemonproto.MethodTaskReleaseClaim, daemonproto.TaskIDParams{TaskID: taskID}, nil)
}

// --- event.TaskUpdater ---

// EnterWorkflowState requires an explicit matching acknowledgment; old peers fail closed.
func (b *pluginLifecycleBackend) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	return hostproto.DecodeProgressReportError(ctx, b.schedulerCommand(ctx, token, daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}, nil))
}

func (b *pluginLifecycleBackend) LogProgress(ctx context.Context, taskID string, percentage int, notes string) error {
	return hostproto.DecodeProgressReportError(ctx, b.schedulerCommand(ctx, taskID, daemonproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: &percentage, Notes: &notes}, nil))
}

func (b *pluginLifecycleBackend) CompleteTask(ctx context.Context, taskID string, summary string) error {
	return b.schedulerCommand(ctx, taskID, daemonproto.SchedulerLifecycleCommand{Kind: "complete", Summary: &summary}, nil)
}

func (b *pluginLifecycleBackend) FailTask(ctx context.Context, taskID string, reason string) error {
	return b.schedulerCommand(ctx, taskID, daemonproto.SchedulerLifecycleCommand{Kind: "fail", Reason: &reason}, nil)
}

func (b *pluginLifecycleBackend) PauseTask(ctx context.Context, taskID string) error {
	return b.route(ctx, daemonproto.MethodTaskPause, daemonproto.TaskIDParams{TaskID: taskID}, nil)
}

// --- event.EscalationCreator ---

func (b *pluginLifecycleBackend) CreateEscalation(ctx context.Context, taskID string, question string, options []string, executorName string, metadata map[string]string, contextSummary string, worktreePath string) error {
	return b.route(ctx, daemonproto.MethodTaskCreateEscalation, daemonproto.TaskCreateEscalationParams{
		TaskID:         taskID,
		Question:       question,
		Options:        options,
		ExecutorName:   executorName,
		Metadata:       metadata,
		ContextSummary: contextSummary,
		WorktreePath:   worktreePath,
	}, nil)
}

// --- session.TaskLister ---

func (b *pluginLifecycleBackend) ListTimedOutTasks(ctx context.Context, claimedBefore time.Time) ([]string, error) {
	var out daemonproto.TaskListTimedOutResult
	if err := b.route(ctx, daemonproto.MethodTaskListTimedOut,
		daemonproto.TaskListTimedOutParams{ClaimedBefore: claimedBefore}, &out); err != nil {
		return nil, err
	}
	return out.TaskIDs, nil
}

// --- work-session callables ---

// daemonLifecycleBeginWorkSession returns a func(context.Context, string, string, string) (string, error) that
// routes work_session_begin over stdio. The plugin handler stamps the daemon
// audit identity + ExecutionSource and uses idempotent BeginOrResume; the host
// closure stays free of any model import (the closure shape is the architectural
// boundary). Wired as the scheduler work-session protocol.
func daemonLifecycleBeginWorkSession(router *plugin.ComponentRouter) func(context.Context, string, string, string) (string, error) {
	b := newPluginLifecycleBackend(router)
	return func(ctx context.Context, taskID, executorName, repoRoot string) (string, error) {
		if _, ok := queuecontract.AcquisitionFromContext(ctx); ok {
			var result daemonproto.SchedulerLifecycleApplyResult
			if err := b.schedulerCommand(ctx, taskID, daemonproto.SchedulerLifecycleCommand{Kind: "session_begin", ExecutorName: &executorName}, &result); err != nil {
				return "", err
			}
			if result.Receipt.SessionID == nil {
				return "", daemonproto.ErrorWithKind("INTERNAL", "scheduler session receipt required", daemonproto.ErrorKindLifecycleRequired)
			}
			return *result.Receipt.SessionID, nil
		}
		var raw json.RawMessage
		if err := b.route(ctx, daemonproto.MethodWorkSessionBegin, daemonproto.WorkSessionBeginParams{
			TaskID:       taskID,
			ExecutorName: executorName,
			RepoRoot:     repoRoot,
		}, &raw); err != nil {
			return "", err
		}
		out, err := daemonproto.DecodeWorkSessionBeginResult(raw)
		if err != nil {
			return "", err
		}
		return out.SessionID, nil
	}
}

// daemonLifecycleEndWorkSession returns a func(context.Context, string, string) that routes
// work_session_end over stdio. Bookkeeping does not block dispatch; the void
// callback reports restart-required refusals in the log. Wired as the work-session closure protocol.
func daemonLifecycleEndWorkSession(router *plugin.ComponentRouter) func(context.Context, string, string) {
	b := newPluginLifecycleBackend(router)
	return func(ctx context.Context, sessionID, status string) {
		if err := router.ValidateBindings("lifecycle end session"); err != nil {
			slog.Error("failed to end work session", "error", err)
			return
		}
		if _, ok := queuecontract.AcquisitionFromContext(ctx); ok {
			return
		} // Composite settlement already closed its exact session.
		if sessionID == "" {
			return
		}
		if err := b.route(ctx, daemonproto.MethodWorkSessionEnd,
			daemonproto.WorkSessionEndParams{SessionID: sessionID, Status: status}, nil); plugin.IsDaemonRestartRequired(err) {
			slog.Error("failed to end work session", "error", err)
		}
	}
}

func (b *pluginLifecycleBackend) route(ctx context.Context, method string, params any, out any) error {
	return routeDaemonMethod(ctx, b.router, "lifecycle", method, params, out, mapPluginLifecycleError)
}

// mapPluginLifecycleError surfaces the wire protocol codes as descriptive errors.
// The lifecycle surface has no neutral sentinel set the host matches on — a gate
// denial / store error is carried as a protocol error (INTERNAL) and must abort
// the operation with an error rather than silently succeeding. This mirrors the
// transition backend's mapping.
func mapPluginLifecycleError(err error) error {
	var pe *plugin.ProtocolError
	if errors.As(err, &pe) {
		return fmt.Errorf("daemon lifecycle operation failed: %w", err)
	}
	return err
}

var (
	_ executor.WorkflowStateReporter    = (*pluginLifecycleBackend)(nil)
	_ daemonscheduler.TaskClaimReleaser = (*pluginLifecycleBackend)(nil)
	_ daemonevent.TaskUpdater           = (*pluginLifecycleBackend)(nil)
	_ daemonevent.EscalationCreator     = (*pluginLifecycleBackend)(nil)
	_ daemonsession.TaskLister          = (*pluginLifecycleBackend)(nil)
)
