package gateprovider_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/gateprovider"
	"wefthq.dev/weft/plugins/weft-local/review"
)

// countingTypedGate satisfies review.Gate[struct{}] for the
// JSONGateFactory cache-name and run-shape tests.
type countingTypedGate struct {
	name     string
	findings []review.Finding
}

func (g countingTypedGate) Name() string { return g.name }
func (g countingTypedGate) Check(_ context.Context, _ struct{}) ([]review.Finding, error) {
	return g.findings, nil
}

// TestJSONGateFactoryCachesName proves the factory uses the gate name
// captured at construction time and reuses it across factory calls,
// without invoking New() to read the name.
func TestJSONGateFactoryCachesName(t *testing.T) {
	var calls atomic.Int32
	factory := gateprovider.JSONGateFactory(gateprovider.JSONGateSpec[struct{}]{
		New: func() review.Gate[struct{}] {
			calls.Add(1)
			return countingTypedGate{name: "cached-name"}
		},
		Dimensions: []review.Dimension{{Name: "Quality", Weight: 1}},
		Threshold:  70.0,
	})

	registered := factory()
	if registered == nil {
		t.Fatal("factory returned nil")
	}
	if got := registered.Name(); got != "cached-name" {
		t.Fatalf("Name() = %q, want cached-name", got)
	}
	if got := registered.Name(); got != "cached-name" {
		t.Fatalf("second Name() = %q, want cached-name", got)
	}
	// New() was called once during factory construction (to capture
	// the gate name); subsequent Name() calls do not invoke it.
	if got := calls.Load(); got != 1 {
		t.Fatalf("factory New called %d times after Name(), want 1", got)
	}
}

// TestJSONGateFactoryEvaluateJSONReturnsRichResult proves the
// EvaluateJSON path produces a coreresult.Result whose Details payload
// round-trips through review.FromCoreResult into the original
// ReviewResult shape.
func TestJSONGateFactoryEvaluateJSONReturnsRichResult(t *testing.T) {
	factory := gateprovider.JSONGateFactory(gateprovider.JSONGateSpec[struct{}]{
		New: func() review.Gate[struct{}] {
			return countingTypedGate{
				name: "richgate",
				findings: []review.Finding{
					{Severity: "MEDIUM", Category: "Quality", Message: "scoped"},
				},
			}
		},
		Dimensions: []review.Dimension{{Name: "Quality", Weight: 1}},
		Threshold:  70.0,
	})
	registered := factory()

	cr, err := process.EvaluateGateJSON(context.Background(), registered, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("EvaluateGateJSON: %v", err)
	}
	if cr == nil {
		t.Fatal("EvaluateGateJSON returned nil result")
	}
	if cr.GateName != "richgate" {
		t.Errorf("GateName = %q, want richgate", cr.GateName)
	}
	rr, decodeErr := review.FromCoreResult(*cr)
	if decodeErr != nil {
		t.Fatalf("FromCoreResult: %v", decodeErr)
	}
	if got := len(rr.Findings); got != 1 {
		t.Fatalf("len(Findings) = %d, want 1", got)
	}
	if rr.Findings[0].Message != "scoped" {
		t.Errorf("Findings[0].Message = %q, want scoped", rr.Findings[0].Message)
	}
}

// TestJSONGateFactoryCheckReturnsCoreGateResult proves the plain
// coregate.Gate.Check path (used when the gate is invoked through
// the standard Check pipeline rather than EvaluateJSON) returns a
// neutral coregate.GateResult that flattens findings into violations.
func TestJSONGateFactoryCheckReturnsCoreGateResult(t *testing.T) {
	factory := gateprovider.JSONGateFactory(gateprovider.JSONGateSpec[struct{}]{
		New: func() review.Gate[struct{}] {
			return countingTypedGate{
				name: "checkgate",
				findings: []review.Finding{
					{Severity: "HIGH", Category: "Quality", Message: "violated", Recommendation: new("fix it")},
				},
			}
		},
		Dimensions: []review.Dimension{{Name: "Quality", Weight: 1}},
		Threshold:  70.0,
	})
	registered := factory()

	cr, err := registered.Check(context.Background(), coregate.StageOutput{Data: struct{}{}})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	neutral, err := process.EvaluateGateJSON(t.Context(), registered, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if cr.Reason == "" || cr.Reason != neutral.Reason {
		t.Fatalf("check reason = %q, neutral reason = %q", cr.Reason, neutral.Reason)
	}
	if cr.GateName != "checkgate" {
		t.Errorf("GateName = %q, want checkgate", cr.GateName)
	}
	if got := len(cr.Violations); got != 1 {
		t.Fatalf("len(Violations) = %d, want 1", got)
	}
	if cr.Violations[0].Description != "violated" {
		t.Errorf("Violations[0].Description = %q, want violated", cr.Violations[0].Description)
	}
	// HIGH severity puts score below threshold; gate must not be Passed.
	if cr.Passed {
		t.Error("Passed = true, want false (HIGH violation should fail the gate)")
	}
}

// TestJSONGateFactoryEvaluateJSONInvalidInput proves boundary decode
// errors surface as process.InvalidGateInputError so callers can
// distinguish them from real gate failures.
func TestJSONGateFactoryEvaluateJSONInvalidInput(t *testing.T) {
	factory := gateprovider.JSONGateFactory(gateprovider.JSONGateSpec[struct{}]{
		New:        func() review.Gate[struct{}] { return countingTypedGate{name: "g"} },
		Dimensions: []review.Dimension{{Name: "Quality", Weight: 1}},
		Threshold:  70.0,
	})
	registered := factory()

	_, err := process.EvaluateGateJSON(context.Background(), registered, json.RawMessage(`not json`))
	if err == nil {
		t.Fatal("expected error on invalid JSON, got nil")
	}
	var invalid *process.InvalidGateInputError
	if !errorsAs(err, &invalid) {
		t.Errorf("err = %v, want InvalidGateInputError", err)
	}
}

// errorsAs is a tiny shim so the test does not pull in the full
// errors package only for As — keeps the test file dependency
// surface tight.
func errorsAs(err error, target any) bool {
	type wrapped interface{ Unwrap() error }
	for err != nil {
		if t, ok := target.(**process.InvalidGateInputError); ok {
			if v, vok := err.(*process.InvalidGateInputError); vok {
				*t = v
				return true
			}
		}
		w, ok := err.(wrapped)
		if !ok {
			return false
		}
		err = w.Unwrap()
	}
	return false
}
