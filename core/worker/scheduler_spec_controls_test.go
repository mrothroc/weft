package worker

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestSchedulerProducer_OpaqueSpecRevisionControls(t *testing.T) {
	for _, input := range []string{"opaque engine input", "{malformed opaque engine input"} {
		t.Run(input, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.lease.Contract.RevisionBudget = 1
			f.lease.TaskSpec = []byte(input)
			f.gates.fn = func(_ context.Context, names []string, attempt int) (*gate.RunResult, error) {
				if attempt == 1 {
					return &gate.RunResult{Accepted: false, GateFamilyName: names[0], Violations: []gate.Violation{{Type: "correctness", Severity: "error", Description: "literal opaque finding"}}}, nil
				}
				return approveResult(names[0]), nil
			}
			if e := f.runner(false, nil).RunWorkflow(t.Context(), f.lease); e != nil {
				t.Fatal(e)
			}
			if len(f.engine.specs) != 2 {
				t.Fatalf("opaque engine attempts=%d", len(f.engine.specs))
			}
			next := string(f.engine.specs[1])
			for _, literal := range []string{"REVISION (attempt 1, gate: inspect)", "[error] correctness: literal opaque finding", input} {
				if !strings.Contains(next, literal) {
					t.Errorf("text revision lost %q: %s", literal, next)
				}
			}
			if !strings.HasSuffix(next, input) {
				t.Fatalf("text fallback rewrote original opaque bytes: %q", next)
			}
			f.trace.wantReports(t, "complete")
			if len(f.backend.records) != 2 || f.backend.records[0].Outcome != "rejected" || f.backend.records[1].Outcome != "passed" {
				t.Fatalf("opaque gate audits=%+v", f.backend.records)
			}
			t.Logf("PARITY_OPAQUE input=%q revised=%q", input, next)
		})
	}
}
