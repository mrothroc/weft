package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

func TestDispatchBindingRecoveryPrecedence(t *testing.T) {
	binding := &taskcoord.TaskBindingRecoveryError{
		BindingID:   "fixture-binding",
		OperationID: "fixture-operation",
		Err:         context.Canceled,
	}
	tests := []struct {
		name    string
		out     dispatch.DispatchOutcome
		err     error
		outcome string
		code    int
	}{
		{
			name: "binding recovery alone", err: binding,
			outcome: "recovery_required", code: 7,
		},
		{
			name: "terminal report error supersedes binding recovery",
			err: errors.Join(binding, &executor.TerminalReportError{
				Report: executor.TerminalReportFail, Err: context.Canceled,
			}),
			outcome: "delivery_unconfirmed", code: 8,
		},
		{
			name: "unconfirmed terminal observation supersedes binding recovery",
			out: dispatch.DispatchOutcome{Observation: &worker.RunObservation{
				Terminal: executor.TerminalReceipt{
					Kind: executor.TerminalReportFail, Attempted: true, Confirmed: false,
				},
			}},
			err: binding, outcome: "delivery_unconfirmed", code: 8,
		},
		{
			name: "wrapped binding recovery", err: fmt.Errorf("fixture wrapper: %w", binding),
			outcome: "recovery_required", code: 7,
		},
		{
			name: "cancellation without prepared terminal", err: context.Canceled,
			outcome: "interrupted", code: 130,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outcome, code := classifyDispatch(tt.out, tt.err)
			if outcome != tt.outcome || code != tt.code {
				t.Fatalf("classifyDispatch() = %s/%d; want %s/%d", outcome, code, tt.outcome, tt.code)
			}
		})
	}
}
