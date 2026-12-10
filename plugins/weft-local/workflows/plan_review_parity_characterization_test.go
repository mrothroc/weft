package workflows

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

type characterizationWorkflowDocument struct {
	Gates map[string]characterizationGate `yaml:"gates"`
}

type characterizationGate struct {
	Deterministic []string                            `yaml:"deterministic"`
	Stochastic    []characterizationStochasticBinding `yaml:"stochastic"`
	Dimensions    map[string]float64                  `yaml:"dimensions"`
	Threshold     float64                             `yaml:"threshold"`
}

type characterizationStochasticBinding struct {
	Endpoint string `yaml:"endpoint"`
	Regime   string `yaml:"regime"`
}

// CHARACTERIZATION / E3 ADJUDICATION (PR #616): the shared gates.plan_review
// scoring block (stochastic bindings, seven dimension weights, and threshold)
// must match exactly across software-engineering.yaml and release-lifecycle.yaml
// and is canonical single-source content; a follow-up E6 chunk will emit it from
// sdlc-contract/workflows/snippets/plan_review_scoring.yaml. The deterministic
// sets are intentionally divergent because release context adds design_coverage;
// do not unify them.
func TestCharacterization_PlanReviewScoringParityAndDeterministicDivergence(t *testing.T) {
	softwareEngineering := characterizationReadPlanReview(t, "software-engineering")
	releaseLifecycle := characterizationReadPlanReview(t, "release-lifecycle")

	wantStochastic := []characterizationStochasticBinding{{
		Endpoint: "review-service",
		Regime:   "llm-plan",
	}}
	if !reflect.DeepEqual(softwareEngineering.Stochastic, wantStochastic) {
		t.Fatalf("software-engineering plan_review stochastic = %+v, want %+v", softwareEngineering.Stochastic, wantStochastic)
	}
	if !reflect.DeepEqual(releaseLifecycle.Stochastic, wantStochastic) {
		t.Fatalf("release-lifecycle plan_review stochastic = %+v, want %+v", releaseLifecycle.Stochastic, wantStochastic)
	}
	if !reflect.DeepEqual(softwareEngineering.Stochastic, releaseLifecycle.Stochastic) {
		t.Fatalf("plan_review stochastic mismatch: software-engineering=%+v release-lifecycle=%+v", softwareEngineering.Stochastic, releaseLifecycle.Stochastic)
	}

	wantDimensions := map[string]float64{
		"task_definition":        0.25,
		"work_breakdown":         0.20,
		"sequencing":             0.15,
		"dependencies":           0.15,
		"risk_management":        0.10,
		"technical_completeness": 0.10,
		"quality_planning":       0.05,
	}
	if !reflect.DeepEqual(softwareEngineering.Dimensions, wantDimensions) {
		t.Fatalf("software-engineering plan_review dimensions = %+v, want %+v", softwareEngineering.Dimensions, wantDimensions)
	}
	if !reflect.DeepEqual(releaseLifecycle.Dimensions, wantDimensions) {
		t.Fatalf("release-lifecycle plan_review dimensions = %+v, want %+v", releaseLifecycle.Dimensions, wantDimensions)
	}
	if !reflect.DeepEqual(softwareEngineering.Dimensions, releaseLifecycle.Dimensions) {
		t.Fatalf("plan_review dimensions mismatch: software-engineering=%+v release-lifecycle=%+v", softwareEngineering.Dimensions, releaseLifecycle.Dimensions)
	}

	if softwareEngineering.Threshold != 5 {
		t.Fatalf("software-engineering plan_review threshold = %v, want 5", softwareEngineering.Threshold)
	}
	if releaseLifecycle.Threshold != 5 {
		t.Fatalf("release-lifecycle plan_review threshold = %v, want 5", releaseLifecycle.Threshold)
	}

	wantSoftwareEngineeringDeterministic := []string{"completeness"}
	wantReleaseLifecycleDeterministic := []string{"completeness", "design_coverage"}
	if !reflect.DeepEqual(softwareEngineering.Deterministic, wantSoftwareEngineeringDeterministic) {
		t.Fatalf("software-engineering plan_review deterministic = %v, want %v", softwareEngineering.Deterministic, wantSoftwareEngineeringDeterministic)
	}
	if !reflect.DeepEqual(releaseLifecycle.Deterministic, wantReleaseLifecycleDeterministic) {
		t.Fatalf("release-lifecycle plan_review deterministic = %v, want %v", releaseLifecycle.Deterministic, wantReleaseLifecycleDeterministic)
	}
}

func characterizationReadPlanReview(t *testing.T, workflowName string) characterizationGate {
	t.Helper()

	data, err := sdlccontract.Read(workflowName)
	if err != nil {
		t.Fatalf("sdlccontract.Read(%q): %v", workflowName, err)
	}

	var doc characterizationWorkflowDocument
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("yaml.Unmarshal(%q): %v", workflowName, err)
	}

	gate, ok := doc.Gates["plan_review"]
	if !ok {
		t.Fatalf("%s gates.plan_review missing", workflowName)
	}
	return gate
}
