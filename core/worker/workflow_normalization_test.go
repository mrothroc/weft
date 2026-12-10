package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestSchedulerProducer_WorkerNormalization(t *testing.T) {
	for _, input := range []string{"{}", "null"} {
		for _, example := range []struct{ name, output string }{{"short", "previous engine output"}, {"empty", ""}, {"truncated", strings.Repeat("x", 2001)}} {
			output := example.output
			t.Run(input+"/"+example.name, func(t *testing.T) {
				defer func() {
					if value := recover(); value != nil {
						t.Fatalf("revision injection panicked for valid nil/object context: %v", value)
					}
				}()
				f := newWorkflowContractFixture(t)
				f.lease.TaskSpec = []byte(input)
				f.lease.Contract.RevisionBudget = 1
				f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) {
					return gate.StageOutput{Data: output}, nil
				}
				f.gates.fn = func(_ context.Context, names []string, attempt int) (*gate.RunResult, error) {
					if attempt == 1 {
						return &gate.RunResult{Accepted: false, GateFamilyName: names[0], Violations: []gate.Violation{{Type: "correctness", Severity: "error", Description: "preserve the exact rejected finding"}}}, nil
					}
					return approveResult(names[0]), nil
				}
				if err := f.runner(false, nil).RunWorkflow(context.Background(), f.lease); err != nil {
					t.Fatal(err)
				}
				if len(f.engine.specs) != 2 {
					t.Fatalf("engine attempts=%d", len(f.engine.specs))
				}
				var first, second map[string]json.RawMessage
				if err := json.Unmarshal(f.engine.specs[0], &first); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(f.engine.specs[1], &second); err != nil {
					t.Fatal(err)
				}
				if first == nil || second == nil {
					t.Fatal("engine received non-writable context")
				}
				if _, exists := first["revision"]; exists {
					t.Fatal("revision injected into first input")
				}
				var revision struct {
					Attempt            int                                            `json:"attempt"`
					GateName           string                                         `json:"gate_name"`
					Findings           []struct{ Severity, Category, Message string } `json:"findings"`
					PriorOutputSummary string                                         `json:"prior_output_summary"`
				}
				if err := json.Unmarshal(second["revision"], &revision); err != nil {
					t.Fatal(err)
				}
				if revision.Attempt != 1 || revision.GateName != "inspect" || len(revision.Findings) != 1 || revision.Findings[0].Message != "preserve the exact rejected finding" || revision.Findings[0].Category != "correctness" || revision.Findings[0].Severity != "error" {
					t.Fatalf("next engine spec lost gate findings: %s", second["revision"])
				}
				want := output
				if len(want) > 2000 {
					want = strings.Repeat("x", 2000) + "...(truncated)"
				}
				if revision.PriorOutputSummary != want {
					t.Fatalf("next engine spec prior_output_summary=%q want=%q", revision.PriorOutputSummary, want)
				}
				if want == "" && strings.Contains(string(second["revision"]), "prior_output_summary") {
					t.Fatal("empty summary should be omitted")
				}
				if len(f.backend.records) != 2 || f.backend.records[0].Outcome != "rejected" || f.backend.records[1].Outcome != "passed" {
					t.Fatalf("audit outcomes=%+v", f.backend.records)
				}
				f.trace.wantReports(t, "complete")
			})
		}
	}
}

func TestSchedulerProducer_WorkerNullRevisionSpec(t *testing.T) {
	defer func() {
		if value := recover(); value != nil {
			t.Fatalf("null context revision panicked: %v", value)
		}
	}()
	lease := executor.TaskLease{TaskSpec: json.RawMessage("null")}
	injectRevisionIntoLease(&lease, 1, "inspect", []gate.Violation{{Type: "correctness", Severity: "error", Description: "preserve the exact rejected finding"}}, nil, nil, "", &gate.StageOutput{Data: "previous engine output"})
	var object map[string]any
	if err := json.Unmarshal(lease.TaskSpec, &object); err != nil || object == nil {
		t.Fatalf("invalid writable context: %s err=%v", lease.TaskSpec, err)
	}
	if !strings.Contains(string(lease.TaskSpec), `"prior_output_summary":"previous engine output"`) {
		t.Fatalf("missing rejected output: %s", lease.TaskSpec)
	}
}
