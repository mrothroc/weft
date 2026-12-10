package design_test

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// TestAC3_UnevaluatedSurfaceNamesDimensionsAndReasons drives the local design
// pipeline on a valid document and asserts the unevaluated dimensions are
// named with their reasons on the struct AND in the summary text. A headless
// struct field is not surfacing (fd12fc07).
func TestAC3_UnevaluatedSurfaceNamesDimensionsAndReasons(t *testing.T) {
	const (
		taskAlignment      = "Task Alignment"
		constraintCoverage = "Constraint Coverage"
	)

	doc := ac1DesignDocument()
	pipeline := newScoringTestPipeline("local")
	result, err := pipeline.Run(context.Background(), design.DesignInput{Document: doc, ProjectID: "project", TaskID: "ac3"})
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}
	if result == nil {
		t.Fatal("pipeline.Run returned nil result")
	}

	// Four dimensions are judged (Completeness, Trade-off Analysis,
	// Actionability, Depth), so this is not the AC9 inability case.
	if result.UnableToEvaluate {
		t.Fatal("UnableToEvaluate = true, want false: four dimensions were judged")
	}

	// The factory checks the project and finds no applicable KB decisions.
	// Task Alignment has no registered check. Security is a third
	// unevaluated dimension on any run where SecurityHeuristicGate found
	// nothing: a clean keyword pass is not a judgement, so it is named with
	// its own reason rather than silently awarded or silently dropped.
	want := map[string]string{
		taskAlignment:      review.ReasonNoGateRegistered,
		constraintCoverage: review.ReasonNoKBDecisionsFound,
		"Security":         review.ReasonNoSecurityFinding,
	}
	got := map[string]string{}
	for _, u := range result.Unevaluated {
		if _, dup := got[u.Name]; dup {
			t.Fatalf("duplicate unevaluated dimension %q", u.Name)
		}
		got[u.Name] = u.Reason
	}
	if len(got) != len(want) {
		t.Fatalf("unevaluated = %v, want exactly %v", got, want)
	}
	for name, reason := range want {
		if got[name] != reason {
			t.Fatalf("unevaluated[%q] reason = %q, want %q", name, got[name], reason)
		}
	}

	// The summary text must name every dimension and reason. The struct
	// field alone is not surfacing.
	for name, reason := range want {
		if !strings.Contains(result.Summary, name) {
			t.Fatalf("summary does not name dimension %q: %q", name, result.Summary)
		}
		if !strings.Contains(result.Summary, reason) {
			t.Fatalf("summary does not name reason %q for %q: %q", reason, name, result.Summary)
		}
	}
}
