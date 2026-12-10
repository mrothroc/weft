package executor

import (
	"context"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestRuntimeRevisionAccountingBaselineGateRetry(t *testing.T) {
	for _, rejectAfterRetry := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject_after_retry=%v", rejectAfterRetry), func(t *testing.T) {
			f := newRunnerContractFixture(t)
			f.lease.Contract.RevisionBudget = 0
			if rejectAfterRetry {
				f.lease.Contract.RevisionBudget = 1
			}
			savedRetry := -1
			f.gates.fn = func(_ context.Context, n int) (*gate.RunResult, error) {
				if n == 1 {
					return nil, context.DeadlineExceeded
				}
				if n == 2 {
					savedRetry = f.store.get(f.lease.TaskID).RetryCount
					if rejectAfterRetry {
						return runnerContractReject(), nil
					}
				}
				return &gate.RunResult{Accepted: true}, nil
			}
			if err := f.runtime(false, nil).Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.trace.wantReports(t, "complete")
			wantEngines, wantRevisions := 1, 0
			if rejectAfterRetry {
				wantEngines, wantRevisions = 2, 1
			}
			result := f.source.lastResult
			if f.engine.calls != wantEngines || f.gates.calls != wantEngines+1 || savedRetry != 1 || result.RevisionCount != wantRevisions || result.Completion == nil || result.Completion.Revisions == nil || *result.Completion.Revisions != wantRevisions {
				t.Fatalf("gate retry changed revision accounting: engines=%d gates=%d retry=%d result=%+v want revisions=%d", f.engine.calls, f.gates.calls, savedRetry, result, wantRevisions)
			}
		})
	}
}
