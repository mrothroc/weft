//go:build darwin

package dispatch

import (
	"context"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

func observeDetached(ctx context.Context) (context.Context, func() *DetachedWarning) {
	// RunOnce reuses this collector. Only read its frozen launch timestamps.
	ctx = executor.WithAttemptDrain(ctx)
	attempt := executor.AttemptDrainFromContext(ctx)
	return ctx, func() *DetachedWarning {
		return detachedProcessWarning(attempt.Snapshot().Evidence, procidentity.DetachedProcesses)
	}
}

func detachedProcessWarning(entries []execproc.ProcessEvidence, scan func(context.Context, time.Time) ([]procidentity.DetachedProcess, error)) *DetachedWarning {
	const unavailable = "Detached process check could not run."
	var first time.Time
	for _, e := range entries {
		if e.NotStarted {
			continue
		}
		birth, err := timefmt.Parse(e.Leader.Birth)
		if err != nil || birth.IsZero() {
			return &DetachedWarning{Message: unavailable}
		}
		if first.IsZero() || birth.Before(first) {
			first = birth
		}
	}
	if first.IsZero() {
		return nil
	}
	rows, err := scan(context.Background(), first)
	if err != nil && rows == nil {
		return &DetachedWarning{Message: unavailable}
	}
	var message string
	if len(rows) > 0 {
		message = "This process started during the run and may belong to it or another agent."
	}
	if err != nil {
		if message != "" {
			message += " "
		}
		message += "Detached process check incomplete."
	}
	if message == "" {
		return nil
	}
	return &DetachedWarning{Message: message, Processes: rows}
}
