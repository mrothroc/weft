package executor

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestConfirmedOutcomePrecedesLoss(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"complete", nil, true},
		{"timeout", fmt.Errorf("wrapped: %w", ErrExecutionTimeout), true},
		{"handled", &HandledRunError{Reason: "accepted fail or escalation"}, true},
		{"handled_progress", errors.Join(&HandledRunError{Reason: "accepted fail"}, &ProgressReportError{Err: context.Canceled}), true},
		{"terminal_recovery", &TerminalReportError{Report: TerminalReportComplete, Err: context.Canceled}, true},
		{"audit_recovery", &GateEvaluationRecoveryError{Err: context.Canceled}, true},
		{"cancelled", context.Canceled, false},
		{"loss", &LeaseLostError{}, false},
		{"progress", &ProgressReportError{Err: context.Canceled}, false},
		{"infrastructure", errors.New("broken provider"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ConfirmedOutcomePrecedesLoss(tc.err); got != tc.want {
				t.Fatalf("outcome precedence got %v want %v for %v", got, tc.want, tc.err)
			}
		})
	}
}
