package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/placement"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/plugin"
)

// DaemonTool implements the Tool interface for daemon runtime operations
// including dispatch, pool scaling, and queue operations.
type DaemonTool struct {
	noProjectStore     *plugin.ProtocolError
	validateBindings   func(string) error
	pool               runtimePoolDeps
	dispatch           dispatchState
	queue              remoteQueueDeps
	result             resultDeps
	observe            observabilityDeps
	pendingEscalations *escalation.PendingReader
	provenance         provenanceDeps
}

// NewDaemonTool creates a new DaemonTool backed by the given ExecutorRegistry.
func NewDaemonTool(registry *executor.ExecutorRegistry) *DaemonTool {
	return &DaemonTool{
		pool: runtimePoolDeps{registry: registry},
		dispatch: dispatchState{
			allowCrossDirectory: true,
		},
	}
}

// NewDaemonToolWithDeps creates a DaemonTool and wires all optional
// collaborators through the grouped dependency bag.
func NewDaemonToolWithDeps(registry *executor.ExecutorRegistry, deps DaemonToolDeps) *DaemonTool {
	tool := NewDaemonTool(registry)
	tool.applyDeps(deps)
	return tool
}

func (t *DaemonTool) applyDeps(deps DaemonToolDeps) {
	t.validateBindings = deps.ValidateBindings
	t.dispatch.placements = deps.Placements
	t.dispatch.sourceRevision = deps.SourceRevision
	t.dispatch.validateTaskWorkflow = deps.ValidateTaskWorkflow
	t.dispatch.gateContextValidator = deps.GateContextValidator
	t.dispatch.adhoc = deps.Adhoc
	t.dispatch.admissionScope = deps.AdmissionScope
	t.dispatch.taskCreator = deps.TaskCreator
	t.dispatch.defaultWorkflow = deps.DefaultWorkflow
	t.observe.eventSubscriber = deps.EventSubscriber
	t.observe.desktopNotifier = deps.DesktopNotifier
	if deps.AllowCrossDirectory != nil {
		t.dispatch.allowCrossDirectory = *deps.AllowCrossDirectory
	}
	t.queue.workerLister = deps.WorkerLister
	t.queue.queueAdmin = deps.QueueAdmin
	t.queue.queueReadHint = deps.QueueReadHint
	t.observe.escalationProvider = deps.EscalationProvider
	t.pendingEscalations = deps.PendingEscalationReader()

	t.dispatch.modelLister = deps.ModelLister
	t.result.patchDownloader = deps.PatchDownloader
	t.queue.statusQuerier = deps.StatusQuerier
	t.dispatch.hydration = deps.DispatchDeps
	t.dispatch.workspaceUploader = deps.WorkspaceUploader
	t.dispatch.enqueuer = deps.Enqueuer
	t.dispatch.localEnqueuer = deps.LocalEnqueuer
	t.dispatch.consumerLiveness = deps.ConsumerLiveness
	t.dispatch.liveness = deps.ConsumerLivenessPolicy
	t.dispatch.projectRoot = deps.ProjectRoot
	t.dispatch.processResolver = deps.ProcessResolver
	t.dispatch.executionTimeout = deps.ExecutionTimeout
	t.dispatch.dispatchConfigSource = deps.DispatchConfigSource
	t.dispatch.modelValidator = deps.ModelValidator
	if lister, ok := deps.ModelValidator.(AvailableModelLister); ok && t.dispatch.modelLister == nil {
		t.dispatch.modelLister = lister
	}
	t.observe.metricsQuerier = deps.MetricsQuerier
	t.observe.costsQuerier = deps.CostsQuerier
	t.provenance.workSessionBeginner = deps.WorkSessionBeginner
	t.provenance.prerequisitePolicy = deps.PrerequisitePolicy
	t.dispatch.workflowStartStateResolver = deps.WorkflowStartStateResolver
}

// defaultExecutionTimeout is the documented fallback cap on a single engine
// execution when no execution_timeout is configured. It mirrors
// daemon.DefaultConfig().ExecutionTimeout so an unconfigured daemon and a
// zero-valued DaemonToolDeps agree on the limit.
const defaultExecutionTimeout = dispatch.DefaultExecutionTimeout

// executionTimeoutContractStringFor renders the per-attempt execution cap for
// the enqueue contract. It is the ONE producer of this value, so the enqueue and
// redispatch paths cannot drift apart. A non-positive value means "unset" and
// yields the documented default rather than silently removing the cap.
func executionTimeoutContractStringFor(timeout time.Duration) string {
	return dispatch.ExecutionTimeoutContractStringFor(timeout)
}

const daemonEnqueueAction = "enqueue"

var daemonActions = []string{
	daemonEnqueueAction, "redispatch", "scale", "status", "profiles", "models", "workers",
	"queue", "list_escalations", "cancel", "requeue", "result", "apply", "output", "metrics", "costs", "worker_liveness",
}

// Definition returns the MCP tool schema for the daemon tool.
func (t *DaemonTool) Definition() gomcp.Tool {
	return gomcp.NewTool("daemon",
		gomcp.WithDescription("Daemon runtime operations. Use `action=enqueue` to dispatch work through the active queue, for example `daemon action=enqueue task_id=<task-id> executor=<engine>`. For push-based remote execution, use `daemon action=enqueue task_id=<task-id> target=remote executor=<engine>` with an explicit executor. "+dispatch.LocalExecutorSelectionHelp+" Use `action=redispatch task_id=<task-id> model=<model>` to resume an escalated workflow with a different model; local redispatch provisions a fresh workspace and leaves the escalated one in place for inspection. Use `action=apply task_id=<task-id>` to download and apply a completed remote worker patch. If model is omitted, the remote worker uses its default model. Use `action=models` to list available models. Use `action=enqueue placement=adhoc` with prompt or task_id for a synchronous single-shot workflow in a per-lease workspace; a taskless prompt requires no SDLC plugin and creates no task. The outcome names its retained local result branch and head commit; nothing is pushed."+daemonObservationRetirementHelp()),
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Description("Operation to perform"),
			gomcp.Enum(slices.Clone(daemonActions)...),
		),
		withDaemonEnqueueProperties,
		gomcp.WithNumber("max_concurrent",
			gomcp.Description("New maximum concurrent sessions (required for scale, must be >= 0)"),
		),
		gomcp.WithString("since",
			gomcp.Description("Time window for aggregation, e.g. '24h', '7d', '30d'. For action=metrics (default: 30d); for action=costs (optional, default: all-time)."),
		),
		gomcp.WithString("group_by",
			gomcp.Description("For action=costs: aggregation dimension — 'executor' (default), 'release', or 'project'."),
			gomcp.Enum("executor", "release", "project"),
		),
		gomcp.WithString("group_id",
			gomcp.Description("For action=costs with group_by=release|project: filter the summary to a single release or project ID. Ignored for group_by=executor."),
		),
		gomcp.WithString("verbosity",
			gomcp.Description("Output verbosity for the result action: 'default' (stderr summary only), 'verbose' (include full stdout transcript), 'quiet' (omit output entirely)"),
			gomcp.Enum("default", "verbose", "quiet"),
		),
		gomcp.WithBoolean("preview",
			gomcp.Description("For action=apply, show patch diff stats only and do not modify the local repo."),
		),
	)
}

// Handle routes a CallToolRequest to the appropriate handler based on the
// "action" parameter.
func (t *DaemonTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	result, err := t.handle(ctx, req)
	if name := strings.TrimSpace(StringArg(req.Params.Arguments, "placement")); result != nil && result.IsError &&
		name != "" && placement.Named(name) && StringArg(req.Params.Arguments, "action") == "enqueue" {
		return result, nil
	}
	if response := renderPlacementRefusal(err); response != nil {
		return response, nil
	}
	if diagnostic := dispatch.DiagnoseAdmissionPolicy(err); diagnostic != nil {
		if result != nil {
			return result, nil
		}
		return renderPoolDispatchRefusal(diagnostic)
	}
	if refusal, ok := dispatch.AsWorkflowSelectionRefusal(err); ok {
		details := map[string]any{"error_kind": refusal.Reason()}
		var invalid *dispatch.ProjectWorkflowInvalidError
		if errors.As(refusal, &invalid) {
			details["path"] = invalid.Path()
			if line := invalid.Line(); line > 0 {
				details["line"] = line
			}
		}
		if strings.TrimSpace(StringArg(req.Params.Arguments, "placement")) == "adhoc" {
			diagnostic := dispatch.DiagnoseAdhoc(dispatch.DispatchOutcome{}, err)
			details["cause"], details["next_step"] = diagnostic.Cause, diagnostic.NextStep
		}
		if diagnostic := refusal.Diagnostic(); diagnostic != "" {
			details["diagnostic"] = diagnostic
		}
		return protocolErrorResult("INVALID_PARAMS", refusal.Remedy(), details), nil
	}
	return result, err
}

// handle shares the action guards between the MCP and in-process CLI routes.
func (t *DaemonTool) handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	action, _ := req.Params.Arguments["action"].(string)
	if !slices.Contains(daemonActions, action) {
		return gomcp.NewToolResultError(fmt.Sprintf("unknown action: %q", action)), nil
	}

	if message := daemonObservationRetirements[action]; message != "" {
		return protocolErrorResult("FAILED_PRECONDITION", message, map[string]any{
			"error_kind": "action_retired",
			"tool":       "daemon",
			"action":     action,
		}), nil
	}

	adhocEnqueue := action == "enqueue" && strings.TrimSpace(StringArg(req.Params.Arguments, "placement")) == "adhoc"
	if refusal := t.noProjectStore; refusal != nil && !projectlessDaemonAction(action, req.Params.Arguments) {
		if adhocEnqueue {
			return renderAdhocDispatchOutcome(dispatch.DispatchOutcome{Placement: "adhoc"}, refusal)
		}
		return protocolErrorResult(refusal.Code, refusal.Message, refusal.Details), nil
	}
	if t.validateBindings != nil {
		if err := t.validateBindings("daemon " + action); err != nil {
			if adhocEnqueue {
				return renderAdhocDispatchOutcome(dispatch.DispatchOutcome{Placement: "adhoc"}, err)
			}
			return gomcp.NewToolResultError(err.Error()), nil
		}
	}

	if daemonActionRequiresRegistry(action) && t.pool.registry == nil {
		return gomcp.NewToolResultError("daemon features unavailable: executor registry not initialized"), nil
	}

	// Gate check: verify action is allowed at current mode.
	if err := CheckGate(fmt.Sprintf("daemon.%s", action)); err != nil {
		return SanitizeError("daemon", err)
	}

	switch action {
	case "enqueue":
		return t.handleEnqueue(ctx, req)
	case "redispatch":
		return t.handleRedispatch(ctx, req)
	case "scale":
		return t.handleScale(ctx, req)
	case "profiles":
		return t.handleProfiles(ctx, req)
	case "models":
		return t.handleModels(ctx, req)
	case "queue":
		return t.handleQueue(ctx)
	case "list_escalations":
		return t.handleListEscalations(ctx)
	case "cancel":
		return t.handleCancel(ctx, req)
	case "requeue":
		return t.handleRequeue(ctx, req)
	case "result":
		return t.handleResult(ctx, req)
	case "apply":
		return t.handleApply(ctx, req)
	case "output":
		return t.handleOutput(ctx, req)
	case "metrics":
		return t.handleMetrics(ctx, req)
	case "costs":
		return t.handleCosts(ctx, req)
	default:
		return gomcp.NewToolResultError(fmt.Sprintf("unknown action: %q", action)), nil
	}
}

func (t *DaemonTool) SetNoProjectStore(refusal *plugin.ProtocolError) {
	t.noProjectStore = refusal
}

func projectlessDaemonAction(action string, args map[string]any) bool {
	switch action {
	case "profiles", "models":
		return true
	case "enqueue":
		return StringArg(args, "placement") == "adhoc" &&
			filepath.IsAbs(StringArg(args, "root")) &&
			strings.TrimSpace(StringArg(args, "prompt")) != "" &&
			StringArg(args, "task_id") == "" && StringArg(args, "project_id") == ""
	default:
		return false
	}
}

func daemonActionRequiresRegistry(action string) bool {
	switch action {
	case "scale", "profiles":
		return true
	default:
		return false
	}
}

// scaleResult is the JSON response for the scale action.
type scaleResult struct {
	Executor       string `json:"executor"`
	OldMax         int    `json:"old_max"`
	NewMax         int    `json:"new_max"`
	ActiveSessions int    `json:"active_sessions"`
	Message        string `json:"message"`
}

func (t *DaemonTool) handleScale(_ context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	execName, _ := req.Params.Arguments["executor"].(string)
	if execName == "" {
		return gomcp.NewToolResultError("invalid: executor name is required for scale action"), nil
	}

	maxRaw, ok := req.Params.Arguments["max_concurrent"].(float64)
	if !ok {
		return gomcp.NewToolResultError("invalid: max_concurrent is required for scale action"), nil
	}
	newMax := int(maxRaw)

	// Get current state for the response.
	var oldMax, activeSessions int
	for _, info := range t.pool.registry.List() {
		if info.Name == execName {
			oldMax = info.MaxConcurrent
			activeSessions = info.ActiveSessions
			break
		}
	}

	if err := t.pool.registry.Scale(execName, newMax); err != nil {
		return SanitizeError("daemon.scale", err)
	}

	slog.Info("MCP daemon scale",
		"executor", execName,
		"old_max", oldMax,
		"new_max", newMax,
	)

	return JsonResult(scaleResult{
		Executor:       execName,
		OldMax:         oldMax,
		NewMax:         newMax,
		ActiveSessions: activeSessions,
		Message:        fmt.Sprintf("scaled %q from %d to %d (runtime only, not persisted)", execName, oldMax, newMax),
	})
}
