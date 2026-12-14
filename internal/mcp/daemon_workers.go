package mcp

import (
	"context"
	"fmt"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

// WorkerLister retrieves the list of available workers/engines.
// Implementations: LocalWorkerLister (runtime registry + project daemon.yaml),
// HTTPWorkerQuerier (plugin-provided, from C2), CompositeWorkerLister (merges both).
type WorkerLister interface {
	ListWorkers(ctx context.Context) ([]WorkerInfo, error)
}

// RowLister is the richer WorkerLister contract: it reports each row with its
// Source tag (and the executor config on configured rows) so handleExecutionList can
// split live worker processes from configured executors without guessing from
// labels. LocalWorkerLister implements it; listers that only implement
// WorkerLister are still accepted and contribute running-process rows only.
type RowLister interface {
	ListRows(ctx context.Context) ([]ListedWorkerRow, error)
}

type QueueAdmin = dispatch.QueueAdmin

// WorkerQuerier is the combined interface for backward compatibility.
// HTTPWorkerQuerier implements this; new code should prefer the split interfaces.
type WorkerQuerier interface {
	WorkerLister
	QueueAdmin
}

type QueuedTaskInfo = dispatch.QueuedTaskInfo

// WorkerInfo describes an available worker or engine. Worker taxonomy
// (class/shape) is carried in Labels using the reserved keys defined in
// internal/workerlabels; there is no typed shape field so this struct names no
// backend vocabulary.
//
// Source discriminates WHAT the row is: "local" is a live worker PROCESS from
// the local runtime registry (identity-verified Status of alive/dead/unknown),
// "configured" is an executor merely DECLARED in daemon.yaml (never a liveness
// claim), and "remote"/"cloud" are plugin-provided fleet rows. Callers that
// only want running processes must filter on Source; handleExecutionList splits
// configured rows out into its own response field.
type WorkerInfo struct {
	WorkerID      string            `json:"worker_id"`
	Engines       []string          `json:"engines,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
	Status        string            `json:"status"`
	Source        string            `json:"source"` // "local", "configured", "remote", or "cloud"
	LastHeartbeat *time.Time        `json:"last_heartbeat,omitempty"`
}

// handleQueue lists all tasks currently in the remote queue.
func (t *DaemonTool) handleQueue(ctx context.Context) (*gomcp.CallToolResult, error) {
	if t.queue.queueAdmin == nil {
		message := "queue listing unavailable: no queue admin configured"
		if t.queue.queueReadHint != "" {
			message += "; " + t.queue.queueReadHint
		}
		return gomcp.NewToolResultError(message), nil
	}

	tasks, err := t.queue.queueAdmin.ListQueuedTasks(ctx)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to list queued tasks: %v", err)), nil
	}

	return JsonResult(map[string]any{
		"tasks": tasks,
		"count": len(tasks),
	})
}

func (t *DaemonTool) handleListEscalations(ctx context.Context) (*gomcp.CallToolResult, error) {
	report, err := t.pendingEscalations.ReadLegacy(ctx)
	if err != nil {
		if result := inboxBusyResult(err); result != nil {
			return result, nil
		}
		return gomcp.NewToolResultError(fmt.Sprintf("failed to list escalations: %v", err)), nil
	}
	return JsonResult(report)
}

// handleCancel cancels a queued task.
func (t *DaemonTool) handleCancel(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	taskID, _ := req.Params.Arguments["task_id"].(string)
	if taskID == "" {
		return gomcp.NewToolResultError("invalid: task_id is required for cancel action"), nil
	}
	handled, err := t.dispatchService().CancelSchedulerTask(ctx, taskID)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to cancel task %s: %v", taskID, err)), nil
	}
	if !handled {
		if t.queue.queueAdmin == nil {
			return t.queueAdminUnavailable("cancel"), nil
		}
		if err = t.queue.queueAdmin.CancelTask(ctx, taskID); err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("failed to cancel task %s: %v", taskID, err)), nil
		}
	}
	return JsonResult(map[string]any{"task_id": taskID, "status": "cancelled"})
}

// handleRequeue requeues a leased task.
func (t *DaemonTool) handleRequeue(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.queue.queueAdmin == nil {
		return t.queueAdminUnavailable("requeue"), nil
	}

	taskID, _ := req.Params.Arguments["task_id"].(string)
	if taskID == "" {
		return gomcp.NewToolResultError("invalid: task_id is required for requeue action"), nil
	}

	if err := t.queue.queueAdmin.RequeueTask(ctx, taskID); err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to requeue task %s: %v", taskID, err)), nil
	}

	return JsonResult(map[string]any{
		"task_id": taskID,
		"status":  "queued",
	})
}

// queueAdminUnavailable names the daemon provider supplied by host composition
// through the liveness client, even when queue administration is not wired.
func (t *DaemonTool) queueAdminUnavailable(action string) *gomcp.CallToolResult {
	owner := "none configured"
	if t.dispatch.consumerLiveness != nil {
		if name := t.dispatch.consumerLiveness.ProviderName(); name != "" {
			owner = name
		}
	}
	return gomcp.NewToolResultError(fmt.Sprintf("%s unavailable: daemon owner %s does not provide queue administration", action, owner))
}
