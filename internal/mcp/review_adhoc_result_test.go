package mcp

import (
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestReviewAdhocResultUsesDispatchTaxonomy pins that the MCP result reports the
// shared dispatch outcome vocabulary, not its own status names.
func TestReviewAdhocResultUsesDispatchTaxonomy(t *testing.T) {
	complete := dispatch.ResultReference{RepositoryLocator: "/repo", RefName: "refs/heads/main", HeadCommit: "head", BaseCommit: "base"}
	cases := []struct {
		name string
		out  dispatch.DispatchOutcome
		err  error
		want string
	}{
		{
			name: "unconfirmed delivery",
			out:  dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true}}},
			want: "delivery_unconfirmed",
		},
		{
			name: "escalated",
			out:  dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportEscalate, Attempted: true, Confirmed: true}}},
			err:  &executor.HandledRunError{Reason: "x"},
			want: "escalated",
		},
		{
			name: "execution timeout",
			out:  dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportFail, Attempted: true, Confirmed: true}}},
			err:  &executor.ExecutionTimeoutError{},
			want: "execution_timeout",
		},
		{
			name: "confirmed complete without a result reference",
			out:  dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true}}},
			want: "infrastructure_error",
		},
		{
			name: "completed",
			out:  dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true}}, Result: &complete},
			want: "completed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := adhocDispatchResult(tc.out, tc.err).Status; got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
}
