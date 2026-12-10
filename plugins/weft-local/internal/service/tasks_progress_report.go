package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// RecordProgressFailure classifies an unsuccessful write and appends a checked
// diagnostic receipt. It does not admit a lifecycle transition or retry the write.
func (s *TaskService) RecordProgressFailure(ctx context.Context, id string, percentage int, message string, cause error) error {
	if cause == nil {
		return nil
	}
	deadline, inherited := ctx.Deadline()
	outcome := executor.ProgressReportUnavailable
	if errors.Is(cause, model.ErrInvalid) || errors.Is(cause, model.ErrForbidden) || errors.Is(cause, model.ErrConflict) || errors.Is(cause, model.ErrNotFound) {
		outcome = executor.ProgressReportRefused
	}
	report := &executor.ProgressReportError{Outcome: outcome, Err: cause}
	if ctx.Err() != nil {
		if outcome == executor.ProgressReportRefused {
			report.Err = errors.Join(cause, fmt.Errorf("progress failure evidence not recorded: %w", ctx.Err()))
		} else {
			report.Err = errors.Join(cause, ctx.Err())
		}
		return report
	}
	if errors.Is(cause, context.Canceled) {
		return cause
	}
	notes, _ := json.Marshal(struct {
		Kind          string `json:"kind"`
		SchemaVersion int    `json:"schema_version"`
		Outcome       string `json:"outcome"`
		Percentage    int    `json:"attempted_percentage"`
		Message       string `json:"attempted_message"`
		Cause         string `json:"cause"`
	}{"progress_report_failure", 1, outcome, percentage, message, cause.Error()})
	var evidenceErr error
	if s.deps.Audit.Progress == nil {
		evidenceErr = errors.New("progress audit store absent")
	} else {
		ceiling := time.Now().Add(10 * time.Second)
		if inherited && deadline.Before(ceiling) {
			ceiling = deadline
		}
		auditCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), ceiling)
		defer cancel()
		if evidenceErr = auditCtx.Err(); evidenceErr == nil {
			_, evidenceErr = s.deps.Audit.Progress.CreateTaskProgress(auditCtx, model.CreateTaskProgress{TaskID: id, Percentage: max(0, min(100, percentage)), Notes: string(notes)})
		}
	}
	if evidenceErr != nil {
		report.Err = errors.Join(cause, fmt.Errorf("progress failure evidence not recorded: %w", evidenceErr))
	}
	return report
}
