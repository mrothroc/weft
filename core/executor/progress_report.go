package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"
)

const (
	ProgressReportRefused     = "refused"
	ProgressReportUnavailable = "unavailable"
)

// ProgressReportError distinguishes rejected writes from unknown acknowledgment.
// Both end execution; the outcome is independent of terminal report delivery.
type ProgressReportError struct {
	Outcome string
	Err     error
}

func (e *ProgressReportError) Error() string {
	return fmt.Sprintf("progress report %s: %v", e.Outcome, e.Err)
}
func (e *ProgressReportError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func (e *ProgressReportError) ProgressReportOutcome() string { return e.Outcome }

// NormalizeProgressReportError accepts neutral classifications from adapters.
// Unknown errors fail closed as unavailable. Explicit outcomes outrank racing
// cancellation; an interrupted, unclassified call retains cancellation semantics.
func NormalizeProgressReportError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if loss := leaseLossCause(ctx, err); loss != nil {
		var terminal *TerminalReportError
		var audit *GateEvaluationRecoveryError
		if (errors.As(err, &terminal) && terminal != nil) || (errors.As(err, &audit) && audit != nil) {
			return err
		}
		if (errors.As(loss, &terminal) && terminal != nil) || (errors.As(loss, &audit) && audit != nil) {
			return loss
		}
		var lost *LeaseLostError
		if errors.As(loss, &lost) && lost != nil {
			return lost
		}
		return loss
	}
	var progress *ProgressReportError
	if errors.As(err, &progress) && progress != nil && (progress.Outcome == ProgressReportRefused || progress.Outcome == ProgressReportUnavailable) {
		return err
	}
	var marker interface{ ProgressReportOutcome() string }
	if errors.As(err, &marker) && marker != nil && nonNilErrorTarget(marker) {
		switch marker.ProgressReportOutcome() {
		case ProgressReportRefused, ProgressReportUnavailable:
			return &ProgressReportError{Outcome: marker.ProgressReportOutcome(), Err: err}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return &ProgressReportError{Outcome: ProgressReportUnavailable, Err: err}
}

// ReportProgress checks one synchronous acknowledgment, retaining its context.
func ReportProgress(ctx context.Context, source TaskSource, token string, percentage int, message string) (result error) {
	ctx, finish := terminalCall(ctx, "progress")
	defer func() { finish(result) }()
	if loss := LeaseLossFromContext(ctx); loss != nil {
		return loss
	}
	if err := terminalContextError(ctx); err != nil {
		if loss := leaseLossCause(ctx, err); loss != nil {
			return loss
		}
		return err
	}
	err := NormalizeProgressReportError(ctx, source.Progress(ctx, token, percentage, message))
	if err == nil {
		return nil
	}
	return fmt.Errorf("progress %d%% (%s): %w", percentage, message, err)
}

// FailProgressReport submits the first and only terminal report after a failed
// progress acknowledgment. Callers clean up only after an accepted Fail.
func FailProgressReport(ctx context.Context, source TaskSource, token, id string, err error) error {
	var terminal *TerminalReportError
	var audit *GateEvaluationRecoveryError
	if (errors.As(err, &terminal) && terminal != nil) || (errors.As(err, &audit) && audit != nil) {
		return err
	}
	if loss := leaseLossCause(ctx, err); loss != nil {
		var lost *LeaseLostError
		if errors.As(loss, &lost) && lost != nil {
			return lost
		}
		return loss
	}
	var progress *ProgressReportError
	if !errors.As(err, &progress) || progress == nil {
		return err
	}
	reason := "PROGRESS_REPORT_" + strings.ToUpper(progress.Outcome) + ": " + err.Error()
	slog.Error("progress acknowledgment failed", "operation", "progress", "outcome", progress.Outcome, "item_id", id, "error", err)
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if failErr := source.Fail(reportCtx, token, reason); failErr != nil {
		return &TerminalReportError{Report: TerminalReportFail, Err: errors.Join(err, failErr)}
	}
	return errors.Join(&HandledRunError{Reason: reason}, err)
}

func nonNilErrorTarget(target any) bool {
	if target == nil {
		return false
	}
	value := reflect.ValueOf(target)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return !value.IsNil()
	default:
		return true
	}
}
