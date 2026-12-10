package worker

import (
	"context"
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type preservationClassifier struct {
	calls    int
	category gate.ViolationCategory
}

func (c *preservationClassifier) Classify(context.Context, gate.Violation) (gate.ViolationCategory, error) {
	c.calls++
	return c.category, nil
}

func TestWorkflowClassifierPreservesSuppliedFindingTypes(t *testing.T) {
	for _, category := range []gate.ViolationCategory{gate.CategoryUnclassified, gate.CategoryTesting} {
		t.Run(string(category), func(t *testing.T) {
			original := []gate.Violation{
				{Type: "provider_note", Description: "Original provider observation", Severity: "INFO"},
				{Type: "scope_note", Description: "Additional scope observation", Severity: "INFO"},
				{Description: "Untyped observation", Severity: "INFO"},
			}
			backend := &auditBackend{}
			engine := &wfMockEngine{}
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				result := approveResult(names[0])
				result.Violations = slices.Clone(original)
				return result, nil
			}}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
			classifier := &preservationClassifier{category: category}
			runner.SetClassifier(classifier)
			lease := runWorkStageCharacterizationLease(runWorkStageSingleGateProcessYAML)
			if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
				t.Fatal(err)
			}
			if len(backend.records) != 1 {
				t.Fatalf("audits: %+v", backend.records)
			}
			want := slices.Clone(original)
			want[2].Type = string(category)
			if !slices.Equal(backend.records[0].Violations, want) {
				t.Errorf("classifier overwrote supplied findings: got %+v, want %+v", backend.records[0].Violations, want)
			}
			if classifier.calls != 1 {
				t.Errorf("classifier called for typed findings: calls=%d, want only one untyped finding", classifier.calls)
			}
		})
	}
}
