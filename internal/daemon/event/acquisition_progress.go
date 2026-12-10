package event

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"log/slog"
	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/executor"
)

// This envelope is constructed by the host before fan-in. Raw/serialized engine
// events cannot select its acquisition, effect identity, session or loss guard.
type acquisitionProgress struct {
	ctx                  context.Context
	event                executor.ProgressEvent
	acquisition, session string
	alive                func() bool
}

func (acquisitionProgress) Type() string { return "daemon_acquisition_progress" }

func BindProgress(ctx context.Context, e executor.ProgressEvent, session string, alive func() bool) (executor.Event, error) {
	w, ok := queuecontract.AcquisitionFromContext(ctx)
	if !ok || e.TaskID != w.Item.Key || alive == nil {
		return nil, errors.New("progress does not match the captured acquisition")
	}
	ctx = queuecontract.WithEffectID(context.WithoutCancel(ctx), uuid.NewString())
	return acquisitionProgress{ctx, e, w.AcquisitionID, session, alive}, nil
}

type AcquisitionSessionTracker interface {
	UpdateAcquisitionProgress(context.Context, string, string, string, int, string) error
	EndAcquisitionSession(context.Context, string, string, string) error
}

func (p *Processor) handleAcquisitionProgress(e acquisitionProgress) {
	if !e.alive() {
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, coreexec.TerminalDrainBudget)
	defer cancel()
	if err := p.tasks.LogProgress(ctx, e.event.TaskID, e.event.Percentage, e.event.Message); err != nil {
		slog.Warn("scheduler progress was not acknowledged", "task_id", e.event.TaskID, "error", err)
		return
	}
	if !e.alive() {
		return
	}
	if tracker, ok := p.sessions.(AcquisitionSessionTracker); ok {
		if err := tracker.UpdateAcquisitionProgress(ctx, e.event.TaskID, e.acquisition, e.session, e.event.Percentage, e.event.Message); err != nil {
			slog.Warn("scheduler progress tracker unavailable", "task_id", e.event.TaskID)
		}
	}
}
