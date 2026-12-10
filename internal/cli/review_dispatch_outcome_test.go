package cli

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestReviewClassifyDispatchMatchesSharedTaxonomy pins that the CLI outcome
// agrees with the shared dispatch taxonomy for every non-presentation outcome.
func TestReviewClassifyDispatchMatchesSharedTaxonomy(t *testing.T) {
	complete := dispatch.ResultReference{RepositoryLocator: "/repo", RefName: "refs/heads/main", HeadCommit: "head", BaseCommit: "base"}
	confirmed := func(kind executor.TerminalReportKind) *worker.RunObservation {
		return &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: kind, Attempted: true, Confirmed: true}}
	}
	cases := []struct {
		name string
		out  dispatch.DispatchOutcome
		err  error
	}{
		{"unconfirmed delivery", dispatch.DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true}}}, nil},
		{"plain failure", dispatch.DispatchOutcome{}, errors.New("x")},
		{"recovery required", dispatch.DispatchOutcome{}, &executor.WorkspaceResultRecoveryError{RootDir: "/r", Err: errors.New("capture")}},
		{"escalated", dispatch.DispatchOutcome{Observation: confirmed(executor.TerminalReportEscalate)}, &executor.HandledRunError{Reason: "x"}},
		{"execution timeout", dispatch.DispatchOutcome{Observation: confirmed(executor.TerminalReportFail)}, &executor.ExecutionTimeoutError{}},
		{"failed", dispatch.DispatchOutcome{Observation: confirmed(executor.TerminalReportFail)}, &executor.HandledRunError{Reason: "y"}},
		{"infrastructure error", dispatch.DispatchOutcome{Observation: confirmed(executor.TerminalReportComplete)}, nil},
		{"completed", dispatch.DispatchOutcome{Observation: confirmed(executor.TerminalReportComplete), Result: &complete}, nil},
		{"interrupted", dispatch.DispatchOutcome{}, context.Canceled},
		{"refused", dispatch.DispatchOutcome{}, errors.New("refused without observation")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantOutcome, wantCode := dispatch.ClassifyOutcome(tc.out, tc.err)
			gotOutcome, gotCode := classifyDispatch(tc.out, tc.err)
			if gotOutcome != wantOutcome || gotCode != wantCode {
				t.Fatalf("classifyDispatch = (%q,%d), shared = (%q,%d)", gotOutcome, gotCode, wantOutcome, wantCode)
			}
		})
	}
}
