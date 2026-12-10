package design

import (
	"context"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestScoringCompatibilityApprovesCompleteDesign(t *testing.T) {
	result, err := newScoringTestPipeline("local").Run(context.Background(), DesignInput{
		Document:  ParseSections(validDesignContent()),
		ProjectID: "project", TaskID: "t1",
	})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if result.Disposition != gate.DispositionApproved {
		t.Fatalf("Disposition = %q, want %q; score=%.1f findings=%+v",
			result.Disposition, gate.DispositionApproved, result.Score, result.Findings)
	}
	if result.Source != "local" {
		t.Fatalf("Source = %q, want %q", result.Source, "local")
	}
}

func TestScoringCompatibilityBlocksMissingRequiredSections(t *testing.T) {
	result, err := newScoringTestPipeline("local").Run(context.Background(), DesignInput{
		Document:  ParseSections(""),
		ProjectID: "project", TaskID: "t1",
	})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if result.Disposition != gate.DispositionNeedsRevision {
		t.Fatalf("Disposition = %q, want %q; score=%.1f findings=%+v",
			result.Disposition, gate.DispositionNeedsRevision, result.Score, result.Findings)
	}
}

// TestScoringCompatibilityMatchesCanonicalConfig pins that the shared
// factory wires the canonical DesignDimensions and DefaultThreshold (not just
// the gate set): for the same input it must yield the identical score and
// disposition as a pipeline built directly from those constants and the
// canonical gate set. This guards against the factory silently drifting to a
// different dimension weighting or threshold.
func TestScoringCompatibilityMatchesCanonicalConfig(t *testing.T) {
	inputs := map[string]DesignInput{
		"complete": {Document: ParseSections(validDesignContent()), ProjectID: "project", TaskID: "t1"},
		"missing":  {Document: ParseSections(""), ProjectID: "project", TaskID: "t1"},
	}
	for name, input := range inputs {
		reference := gate.NewPipeline(
			"local",
			DesignDimensions,
			DefaultThreshold,
			NewStructuralGate(),
			NewSecurityHeuristicGate(),
		).WithBlockingFinding(IsBlockingDesignFinding)

		want, err := reference.Run(context.Background(), input)
		if err != nil {
			t.Fatalf("%s: reference Run error: %v", name, err)
		}
		got, err := newScoringTestPipeline("local").Run(context.Background(), input)
		if err != nil {
			t.Fatalf("%s: factory Run error: %v", name, err)
		}
		if got.Score != want.Score {
			t.Fatalf("%s: Score = %.4f, want %.4f", name, got.Score, want.Score)
		}
		if got.Disposition != want.Disposition {
			t.Fatalf("%s: Disposition = %q, want %q", name, got.Disposition, want.Disposition)
		}
	}
}

func TestDesignReviewGateFactoriesOrder(t *testing.T) {
	factories := DesignReviewGateFactories(emptyDecisionSearch)
	if len(factories) != 3 {
		t.Fatalf("len(DesignReviewGateFactories(emptyDecisionSearch)) = %d, want 3", len(factories))
	}

	wantNames := []string{"StructuralGate", "SecurityHeuristicGate", gate.KBConstraintCheckName}
	for i, want := range wantNames {
		got := factories[i]().Name()
		if got != want {
			t.Fatalf("factory %d gate Name() = %q, want %q", i, got, want)
		}
	}
}

func validDesignContent() string {
	return `{
		"problem_analysis": {
			"context": "Users need reliable onboarding with clear operational limits.",
			"requirements": {"must_have": "self-service setup"},
			"limits": ["ship without changing existing authentication"],
			"assumptions": ["users have verified email addresses"]
		},
		"proposed_solution": {
			"approach": "Add a guided setup flow backed by existing account services.",
			"architecture": {"frontend": "existing UI", "backend": "Go service endpoint"},
			"alternatives_considered": [
				{"name": "Single-page setup", "reason_rejected": "Harder to validate incrementally"}
			]
		},
		"implementation_plan": {
			"phases": [
				{"name": "Phase 1", "description": "Add data model and service checks"},
				{"name": "Phase 2", "description": "Wire the setup flow and tests"}
			]
		},
		"technical_decisions": {
			"patterns": ["reuse existing service boundaries"],
			"libraries": ["standard Go validation"]
		},
		"testing_strategy": {
			"unit_tests": ["parser and validation coverage"],
			"integration_tests": ["setup flow against service boundary"]
		},
		"risk_assessment": {
			"identified_risks": ["partial setup state"],
			"mitigations": ["transactional updates and retry-safe operations"]
		}
	}`
}
