// Package event provides the event processor for the weft daemon. It consumes
// executor events from a channel and translates them into task state transitions
// and session lifecycle operations.
package event

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
)

// TaskUpdater applies task state transitions in response to executor events.
type TaskUpdater interface {
	LogProgress(ctx context.Context, taskID string, percentage int, notes string) error
	CompleteTask(ctx context.Context, taskID string, summary string) error
	FailTask(ctx context.Context, taskID string, reason string) error
	PauseTask(ctx context.Context, taskID string) error
}

// EscalationCreator creates escalation records when an executor needs human input.
type EscalationCreator interface {
	CreateEscalation(ctx context.Context, taskID string, question string, options []string, executorName string, metadata map[string]string, contextSummary string, worktreePath string) error
}

// EscalationNotifier sends escalation notifications to external surfaces.
// Mode 3 implementations route through the ComponentRouter to the BFF/web dashboard.
// Mode 1/2 implementations are typically no-ops since escalations are surfaced
// via MCP task queries against the local escalation store.
type EscalationNotifier interface {
	NotifyEscalation(ctx context.Context, notification EscalationNotification) error
}

// EscalationNotification contains the data sent to external escalation surfaces.
type EscalationNotification struct {
	TaskID         string   `json:"task_id"`
	Question       string   `json:"question"`
	Options        []string `json:"options"`
	EscalatedAt    string   `json:"escalated_at"`
	EscalatedBy    string   `json:"escalated_by"`
	ContextSummary string   `json:"context_summary"`
	WorktreePath   string   `json:"worktree_path"`
}

// SessionTracker manages session lifecycle in response to executor events.
type SessionTracker interface {
	UpdateProgress(ctx context.Context, taskID string) error
	EndSession(ctx context.Context, taskID string) error
}

// CostRecorder records token usage and cost data for executor sessions.
// It is optional — if nil, cost tracking is skipped.
type CostRecorder interface {
	RecordUsage(ctx context.Context, taskID string, executorName string, usage *executor.TokenUsage) error
}

// Processor consumes executor events and dispatches them to the appropriate
// task updater, session tracker, and escalation creator callbacks.
type Processor struct {
	tasks      TaskUpdater
	sessions   SessionTracker
	escalation EscalationCreator
	notifier   EscalationNotifier
	costs      CostRecorder
}

// NewProcessor creates a new event processor with the given dependencies.
func NewProcessor(tasks TaskUpdater, sessions SessionTracker, escalation EscalationCreator) *Processor {
	return &Processor{
		tasks:      tasks,
		sessions:   sessions,
		escalation: escalation,
	}
}

// SetCostRecorder configures an optional cost recorder that is called on
// CompleteEvent and FailedEvent to track token usage and costs.
// Pass nil to disable cost tracking (default).
func (p *Processor) SetCostRecorder(cr CostRecorder) {
	p.costs = cr
}

// SetEscalationNotifier configures an optional notifier that is called after
// an escalation is created. When set, the processor sends an
// EscalationNotification to the notifier (e.g., for Mode 3 cloud routing).
// Pass nil to disable notification (Mode 1/2 default).
func (p *Processor) SetEscalationNotifier(notifier EscalationNotifier) {
	p.notifier = notifier
}

// Process blocks and reads events from the channel until the channel is closed
// or the context is cancelled. Each event is dispatched to the appropriate
// handler. Errors from callbacks are logged but do not stop processing.
func (p *Processor) Process(ctx context.Context, events <-chan executor.Event) {
	for {
		select {
		case evt, ok := <-events:
			if !ok {
				return
			}
			callbackCtx, cancel := context.WithTimeout(ctx, coreexec.TerminalDrainBudget)
			p.dispatch(callbackCtx, evt)
			cancel()
		case <-ctx.Done():
			return
		}
	}
}

func (p *Processor) dispatch(ctx context.Context, evt executor.Event) {
	switch e := evt.(type) {
	case acquisitionProgress:
		p.handleAcquisitionProgress(e)
	case AttemptEvent:
		p.deliverAttempt(ctx, e.Attempt)
	case executor.ProgressEvent:
		p.handleProgress(ctx, e)
	case executor.CompleteEvent:
		p.handleComplete(ctx, e)
	case executor.FailedEvent:
		p.handleFailed(ctx, e)
	case executor.EscalateEvent:
		p.handleEscalate(ctx, e)
	default:
		slog.Warn("unknown event type", "type", evt.Type())
	}
}

func (p *Processor) handleProgress(ctx context.Context, e executor.ProgressEvent) {
	if err := p.sessions.UpdateProgress(ctx, e.TaskID); err != nil {
		slog.Error("failed to update session progress", "task_id", e.TaskID, "error", err)
	}

	if err := p.tasks.LogProgress(ctx, e.TaskID, e.Percentage, e.Message); err != nil {
		slog.Error("failed to log task progress", "task_id", e.TaskID, "error", err)
	}
}

func (p *Processor) handleComplete(ctx context.Context, e executor.CompleteEvent) {
	summary := formatEvidenceSummary(e.Evidence)

	if err := p.tasks.CompleteTask(ctx, e.TaskID, summary); err != nil {
		slog.Error("failed to complete task", "task_id", e.TaskID, "error", err)
	}

	if err := p.sessions.EndSession(ctx, e.TaskID); err != nil {
		slog.Error("failed to end session", "task_id", e.TaskID, "error", err)
	}

	if p.costs != nil && e.Usage != nil {
		if err := p.costs.RecordUsage(ctx, e.TaskID, "", e.Usage); err != nil {
			slog.Error("failed to record cost", "task_id", e.TaskID, "error", err)
		}
	}
}

func (p *Processor) handleFailed(ctx context.Context, e executor.FailedEvent) {
	reason := fmt.Sprintf("%s (attempt %d)", e.Reason, e.AttemptCount)

	if !e.SuppressFailureReport {
		if err := p.tasks.FailTask(ctx, e.TaskID, reason); err != nil {
			slog.Error("failed to fail task", "task_id", e.TaskID, "error", err)
		}
	}

	if err := p.sessions.EndSession(ctx, e.TaskID); err != nil {
		slog.Error("failed to end session", "task_id", e.TaskID, "error", err)
	}

	if p.costs != nil && e.Usage != nil {
		if err := p.costs.RecordUsage(ctx, e.TaskID, "", e.Usage); err != nil {
			slog.Error("failed to record cost", "task_id", e.TaskID, "error", err)
		}
	}
}

func (p *Processor) handleEscalate(ctx context.Context, e executor.EscalateEvent) {
	if err := p.tasks.PauseTask(ctx, e.TaskID); err != nil {
		slog.Error("failed to pause task", "task_id", e.TaskID, "error", err)
	}

	worktreePath := e.Metadata[MetadataKeyWorktreePath]
	if err := p.escalation.CreateEscalation(ctx, e.TaskID, e.Question, e.Options, "", e.Metadata, "", worktreePath); err != nil {
		slog.Error("failed to create escalation", "task_id", e.TaskID, "error", err)
	}

	p.notifyEscalation(ctx, e)
}

func (p *Processor) notifyEscalation(ctx context.Context, e executor.EscalateEvent) {
	worktreePath := e.Metadata[MetadataKeyWorktreePath]
	// Notify external surface if a notifier is configured (Mode 3).
	if p.notifier != nil {
		notification := EscalationNotification{
			TaskID:   e.TaskID,
			Question: e.Question,
			Options:  e.Options,
			// timefmt-format-allow: EscalationNotification DTO sent to the external notifier; the escalation store write (CreateEscalation) stamps its own timestamp via timefmt, never this value
			EscalatedAt:  time.Now().UTC().Format(time.RFC3339),
			EscalatedBy:  "", // executor name not on EscalateEvent
			WorktreePath: worktreePath,
		}
		if err := p.notifier.NotifyEscalation(ctx, notification); err != nil {
			slog.Error("failed to notify escalation", "task_id", e.TaskID, "error", err)
		}
	}
}

// formatEvidenceSummary creates a human-readable summary from evidence items.
func formatEvidenceSummary(evidence []executor.Evidence) string {
	if len(evidence) == 0 {
		return "completed"
	}

	var parts []string
	for _, e := range evidence {
		parts = append(parts, fmt.Sprintf("[%s] %s", e.Type, e.Content))
	}
	return strings.Join(parts, "; ")
}
