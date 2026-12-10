package mcp

import (
	"context"
	"fmt"
	"log/slog"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/internal/worker/roster"
)

// handleExecutionList lists live workers and the project's configured executors. The
// two are reported SEPARATELY and are never conflated: "workers" holds rows for
// live worker processes (plus plugin-provided remote/cloud rows), while
// "configured_executors" holds the executors declared in the project's
// daemon.yaml, in config order. Nothing synthetic is ever presented as an idle
// worker, so a project with zero running workers reports zero live workers.
func (t *WorkerTool) handleExecutionList(ctx context.Context) (*gomcp.CallToolResult, error) {
	if t.workerLister == nil {
		return gomcp.NewToolResultError("worker listing unavailable: no worker lister configured"), nil
	}

	workers := []WorkerInfo{}
	configured := []ExecutorSummary{}

	if rowLister, ok := t.workerLister.(RowLister); ok {
		rows, err := rowLister.ListRows(ctx)
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("failed to list workers: %v", err)), nil
		}
		for _, row := range rows {
			if row.Source == SourceConfigured {
				if row.Executor != nil {
					configured = append(configured, *row.Executor)
				}
				continue
			}
			workers = append(workers, row.Info)
		}
	} else {
		listed, err := t.workerLister.ListWorkers(ctx)
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("failed to list workers: %v", err)), nil
		}
		// A plain lister carries no executor config, but the workers array still
		// means live or fleet processes only, whatever the lister returns.
		for _, w := range listed {
			if w.Source != SourceConfigured {
				workers = append(workers, w)
			}
		}
	}

	liveCount := 0
	for _, w := range workers {
		// Local roster rows say "alive"; remote and cloud fleets report their
		// provider's statuses, which isWorkerOnline already classifies.
		if w.Status == roster.StateAlive || isWorkerOnline(w.Status) {
			liveCount++
		}
	}

	return JsonResult(map[string]any{
		"workers":              workers,
		"count":                len(workers),
		"live_count":           liveCount,
		"configured_executors": configured,
	})
}

// executorStatusInfo is the JSON representation of an executor's pool status.
type executorStatusInfo struct {
	Name           string `json:"name"`
	Adapter        string `json:"adapter"`
	Model          string `json:"model,omitempty"`
	CostTier       string `json:"cost_tier,omitempty"`
	MaxConcurrent  int    `json:"max_concurrent"`
	ActiveSessions int    `json:"active_sessions"`
	Available      int    `json:"available"`
}

// poolStatus is the JSON response for the worker registry view.
type poolStatus struct {
	Executors         []executorStatusInfo `json:"executors"`
	AtCapacity        bool                 `json:"at_capacity"`
	Total             int                  `json:"total_executors"`
	EscalatedTasks    int                  `json:"escalated_tasks"`
	EscalationMessage string               `json:"escalation_message,omitempty"`
	// Populated when a provenance.ProvenanceReporter is wired. One row per active work
	// session in the daemon's projectRoot (or a single synthetic
	// no_active_session row when there are none). Field stays absent in JSON
	// when the reporter is nil — callers see the original poolStatus shape
	// unchanged. PolicyOwner surfaces the reporter's owning plugin so
	// operators can attribute the status to the right policy implementation.
	//
	// Field names align with AuthTool's status surface (policy_owner +
	// provenance_error at the top level, primer_status/policy_owner on
	// each row) so operators see a consistent vocabulary across both
	// status tools.
	ActiveWorkSessions []provenance.ProvenanceStatus `json:"active_work_sessions,omitempty"`
	PolicyOwner        string                        `json:"policy_owner,omitempty"`
	ProvenanceError    string                        `json:"provenance_error,omitempty"`
}

func (t *WorkerTool) handleRegistryList(ctx context.Context) (*gomcp.CallToolResult, error) {
	if t.registry == nil {
		return gomcp.NewToolResultError("daemon features unavailable: executor registry not initialized"), nil
	}
	infos := t.registry.List()

	result := poolStatus{
		Executors:  make([]executorStatusInfo, len(infos)),
		AtCapacity: t.registry.AtCapacity(),
		Total:      len(infos),
	}

	for i, info := range infos {
		result.Executors[i] = executorStatusInfo{
			Name:           info.Name,
			Adapter:        info.Adapter,
			Model:          info.Model,
			CostTier:       info.CostTier,
			MaxConcurrent:  info.MaxConcurrent,
			ActiveSessions: info.ActiveSessions,
			Available:      info.MaxConcurrent - info.ActiveSessions,
		}
	}

	if t.escalationProvider != nil {
		pending, err := t.escalationProvider.ListPendingEscalations(ctx)
		if err != nil {
			if plugin.IsDaemonRestartRequired(err) {
				return gomcp.NewToolResultError(err.Error()), nil
			}
			slog.Debug("failed to list pending escalations for worker registry view", "error", err)
		} else {
			result.EscalatedTasks = len(pending)
			if len(pending) > 0 {
				result.EscalationMessage = "Pending escalations need human attention. Use " + ToolCmd("worker", workerEscalationsAction) + " for details."
			}
		}
	}

	// Enrich with active work session provenance when a reporter is wired.
	// Reporter is invoked with t.projectRoot so the daemon scope
	// matches the project the daemon was started in (avoid showing
	// sessions from unrelated projects). Reporter errors are non-fatal —
	// surface in ProvenanceError so operators see the failure without
	// losing the executor pool view.
	if t.provenanceReporter != nil {
		rows, err := t.provenanceReporter.ActiveProvenance(ctx, t.projectRoot)
		if err != nil {
			if plugin.IsDaemonRestartRequired(err) {
				return gomcp.NewToolResultError(err.Error()), nil
			}
			result.ProvenanceError = err.Error()
			slog.Warn("worker registry provenance reporter failed", "error", err)
		} else {
			result.ActiveWorkSessions = rows
		}
		if owner := t.provenanceReporter.PolicyOwner(); owner != "" {
			result.PolicyOwner = owner
		}
	}

	return JsonResult(result)
}
