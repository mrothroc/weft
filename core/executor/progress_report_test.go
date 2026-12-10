package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type reportMarker struct {
	outcome string
	cause   error
}

func (e reportMarker) Error() string                 { return e.cause.Error() }
func (e reportMarker) Unwrap() error                 { return e.cause }
func (e reportMarker) ProgressReportOutcome() string { return e.outcome }

func TestProgressReportClassification(t *testing.T) {
	cause := errors.New("lost acknowledgment")
	for _, tc := range []struct {
		name   string
		err    error
		want   string
		cancel bool
	}{
		{"accepted", nil, "", false},
		{"refused", fmt.Errorf("wrapped: %w", reportMarker{"refused", cause}), "refused", false},
		{"unavailable", reportMarker{"unavailable", cause}, "unavailable", false},
		{"unknown_marker", reportMarker{"unexpected", cause}, "unavailable", false},
		{"unmarked", cause, "unavailable", false},
		{"deadline", context.DeadlineExceeded, "unavailable", false},
		{"cancel", context.Canceled, "", false},
		{"parent_cancel", cause, "", true},
		{"explicit_refusal_race", reportMarker{"refused", context.Canceled}, "refused", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			err := NormalizeProgressReportError(ctx, tc.err)
			var progress *ProgressReportError
			if tc.want == "" {
				if errors.As(err, &progress) {
					t.Fatalf("cancellation/acceptance classified: %v", err)
				}
				if tc.err == nil && err != nil {
					t.Fatal(err)
				}
				if tc.err != nil && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			if !errors.As(err, &progress) || progress.Outcome != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("classification/cause lost: %v", err)
			}
		})
	}
}

func TestProgressReportCancellationAndTerminalDelivery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	source := &MockTaskSource{ProgressFn: func(context.Context, string, int, string) error {
		cancel()
		return reportMarker{"refused", context.Canceled}
	}}
	count := 0
	source.FailFn = func(ctx context.Context, _ string, reason string) error {
		count++
		if ctx.Err() != nil {
			t.Error("terminal report inherited cancellation")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("terminal report unbounded")
		}
		if !strings.Contains(reason, "PROGRESS_REPORT_REFUSED") {
			t.Error(reason)
		}
		return nil
	}
	err := FailProgressReport(ctx, source, "token", "item", ReportProgress(ctx, source, "token", 20, "working"))
	var handled *HandledRunError
	var progress *ProgressReportError
	if count != 1 || !errors.As(err, &handled) || !errors.As(err, &progress) || !errors.Is(err, context.Canceled) {
		t.Fatalf("explicit refusal hidden by cancellation: %v", err)
	}
}

func TestNormalizeProgressReportErrorIdempotent(t *testing.T) {
	for _, outcome := range []string{ProgressReportRefused, ProgressReportUnavailable} {
		cause := errors.New("acknowledgment rejected")
		progress := &ProgressReportError{Outcome: outcome, Err: cause}
		for _, original := range []error{progress, fmt.Errorf("route: %w", progress), errors.Join(progress, errors.New("other detail"))} {
			got := NormalizeProgressReportError(context.Background(), original)
			if got != original || !errors.Is(got, cause) {
				t.Fatalf("normalized progress error was rewrapped: got=%v original=%v", got, original)
			}
		}
	}
	invalid := &ProgressReportError{Outcome: "unknown", Err: errors.New("invalid classification")}
	var normalized *ProgressReportError
	if got := NormalizeProgressReportError(context.Background(), invalid); !errors.As(got, &normalized) || normalized.Outcome != ProgressReportUnavailable {
		t.Fatalf("unknown progress classification did not fail closed: %v", got)
	}
}
