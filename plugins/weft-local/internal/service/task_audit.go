package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

type taskAuditor struct {
	ports  AuditPorts
	logger *slog.Logger
}

func (s *TaskService) taskAuditor() taskAuditor {
	return taskAuditor{ports: s.deps.Audit, logger: s.logger}
}

func (a taskAuditor) logTransition(ctx context.Context, taskID string, from, to model.TaskStatus, changedBy, reason string) error {
	if a.ports.StatusLog == nil {
		return fmt.Errorf("status history store is absent: %w", shared.ErrCapabilityUnavailable)
	}
	if _, err := a.ports.StatusLog.CreateStatusTransition(ctx, model.CreateStatusTransition{
		TaskID:     taskID,
		FromStatus: string(from),
		ToStatus:   string(to),
		ChangedBy:  changedBy,
		Reason:     reason,
	}); err != nil {
		a.logger.Warn("failed to log status transition", "task_id", taskID, "from_status", from, "to_status", to, "error", err)
		return err
	}
	return nil
}

// logTransitionsBatch records audit entries for a batch of status transitions.
// Batch-capable status-log ports write all entries atomically. Other ports get
// a single summary row so callers never leave a partial per-task trail.
// This off-completion-path sibling remains best effort; batch lifecycle/audit
// atomicity is not repaired by the completion transaction below.
func (a taskAuditor) logTransitionsBatch(ctx context.Context, entries []model.CreateStatusTransition) {
	if a.ports.StatusLog == nil || len(entries) == 0 {
		return
	}
	if batchStore, ok := a.ports.StatusLog.(storage.BatchStatusLogStore); ok {
		if err := batchStore.BatchCreateStatusTransitions(ctx, entries); err != nil {
			a.logger.Warn("failed to batch log status transitions", "count", len(entries), "error", err)
			// Fall through to the summary row so the trail stays coherent.
		} else {
			return
		}
	}

	summary := batchStatusTransitionSummary(entries)
	if _, err := a.ports.StatusLog.CreateStatusTransition(ctx, summary); err != nil {
		a.logger.Warn("failed to log status transition batch summary", "task_id", summary.TaskID, "count", len(entries), "error", err)
	}
}

func batchStatusTransitionSummary(entries []model.CreateStatusTransition) model.CreateStatusTransition {
	first := entries[0]
	pairs := batchStatusTransitionPairs(entries)
	reason := fmt.Sprintf("%s summary: %d transitions", batchTransitionReason, len(entries))
	if len(pairs) > 1 {
		if b, err := json.Marshal(pairs); err == nil {
			reason += "; pairs=" + string(b)
		} else {
			reason += "; pairs=" + fallbackBatchStatusTransitionPairs(pairs)
		}
	}

	// The status-log schema requires a task_id, so the summary attaches to the
	// first changed task while the reason records the full batch size. Summary
	// attribution mirrors the source entry; SystemAgentID is a producer default,
	// not a summary override.
	fromStatus, toStatus := pairs[0].From, pairs[0].To
	if len(pairs) > 1 {
		fromStatus, toStatus = "", ""
	}
	return model.CreateStatusTransition{
		TaskID:     first.TaskID,
		FromStatus: fromStatus,
		ToStatus:   toStatus,
		ChangedBy:  first.ChangedBy,
		Reason:     reason,
	}
}

type batchStatusTransitionPair struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
}

func batchStatusTransitionPairs(entries []model.CreateStatusTransition) []batchStatusTransitionPair {
	type pairKey struct {
		from string
		to   string
	}
	counts := make(map[pairKey]int)
	for _, entry := range entries {
		counts[pairKey{from: entry.FromStatus, to: entry.ToStatus}]++
	}
	pairs := make([]batchStatusTransitionPair, 0, len(counts))
	for key, count := range counts {
		pairs = append(pairs, batchStatusTransitionPair{
			From:  key.from,
			To:    key.to,
			Count: count,
		})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].From != pairs[j].From {
			return pairs[i].From < pairs[j].From
		}
		return pairs[i].To < pairs[j].To
	})
	return pairs
}

func fallbackBatchStatusTransitionPairs(pairs []batchStatusTransitionPair) string {
	parts := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		parts = append(parts, fmt.Sprintf("%s->%s:%d", pair.From, pair.To, pair.Count))
	}
	return strings.Join(parts, ",")
}

func (a taskAuditor) logWorkEvent(ctx context.Context, taskID, agentName string, eventType string, summary string) error {
	if a.ports.WorkLog == nil {
		return fmt.Errorf("work log store is absent: %w", shared.ErrCapabilityUnavailable)
	}
	if _, err := a.ports.WorkLog.CreateWorkLog(ctx, model.CreateWorkLog{
		TaskID:    taskID,
		AgentName: agentName,
		EventType: eventType,
		Summary:   summary,
	}); err != nil {
		a.logger.Warn("failed to create work log", "task_id", taskID, "error", err)
		return err
	}
	return nil
}
