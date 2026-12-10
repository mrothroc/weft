package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

func (h *Handler) updateWithHistoryFrom(ctx context.Context, current *Task, id string, patch LifecyclePatch, actor, reason string) (*Task, error) {
	if patch.Status != nil && *patch.Status == StatusInProgress {
		if current == nil {
			var err error
			current, err = h.Store.GetTask(ctx, id)
			if err != nil {
				return nil, err
			}
			if current == nil {
				return nil, ErrNotFound
			}
		}
		if current.Status != StatusInProgress {
			if h.ImplementationEntry == nil {
				return nil, fmt.Errorf("task %s: implementation entry policy unavailable: %w", id, ErrInvalid)
			}
			if err := h.ImplementationEntry.CheckImplementationEntry(ctx, current); err != nil {
				return nil, err
			}
		}
	}
	store, ok := h.Store.(AuditedTaskStore)
	if !ok {
		return nil, fmt.Errorf("task %s: atomic lifecycle history is required before mutation: %w", id, ErrCapabilityUnavailable)
	}
	var recorded bool
	patch.WriteStatusHistory = true
	patch.ChangedBy = actor
	patch.ChangeReason = &reason
	patch.StatusHistoryRecorded = &recorded
	updated, err := store.UpdateLifecycleWithAudit(ctx, id, patch)
	if err != nil {
		return nil, err
	}
	if !recorded {
		// An opted-in adapter violated its contract. Do not turn a missing
		// confirmation into a second, non-atomic write or a success receipt.
		return nil, fmt.Errorf("task %s: audited lifecycle store did not confirm committed history", id)
	}
	return updated, nil
}

func (h *Handler) recordLifecycleWork(ctx context.Context, id, actor, event, summary string) error {
	if h.Audit == nil {
		// Status history already persisted the summary atomically. Supplemental
		// work logs are optional; cloud legitimately has no persistence surface.
		slog.Debug("supplemental task work log unavailable", "task_id", id)
		return nil
	}
	err := h.Audit.RecordWork(ctx, id, actor, event, summary)
	if errors.Is(err, ErrCapabilityUnavailable) {
		// Absence by design differs from a failed write. Never apply this
		// exception to the required status-history transaction above.
		slog.Debug("supplemental task work log unavailable", "task_id", id, "error", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("task %s: lifecycle and status history committed, but supplemental work log failed: %w", id, err)
	}
	return nil
}
