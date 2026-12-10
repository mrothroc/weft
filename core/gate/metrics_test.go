package gate

import (
	"math"
	"testing"
)

const floatTol = 1e-9

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < floatTol
}

// ---------- Omega (overlap ratio) ----------

func TestMetricsCollector_Omega_FullyIndependent(t *testing.T) {
	// Two gates, each reporting a unique violation type.
	// union = {A, B}, sizes = 1 + 1 = 2
	// omega = 1 - 2/2 = 0
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "A"}}},
		{GateName: "gate2", Passed: false, Violations: []Violation{{Type: "B"}}},
	})

	omega := mc.Omega()
	if !almostEqual(omega, 0) {
		t.Fatalf("expected omega=0 for independent gates, got %f", omega)
	}
}

func TestMetricsCollector_Omega_FullyOverlapping(t *testing.T) {
	// Two gates both reporting the same single violation type.
	// union = {A}, sizes = 1 + 1 = 2
	// omega = 1 - 1/2 = 0.5
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "A"}}},
		{GateName: "gate2", Passed: false, Violations: []Violation{{Type: "A"}}},
	})

	omega := mc.Omega()
	if !almostEqual(omega, 0.5) {
		t.Fatalf("expected omega=0.5 for two gates with identical type sets, got %f", omega)
	}
}

func TestMetricsCollector_Omega_ThreeGatesSameType(t *testing.T) {
	// Three gates all reporting the same violation type.
	// union = {A}, sizes = 1 + 1 + 1 = 3
	// omega = 1 - 1/3 ≈ 0.667
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "g1", Passed: false, Violations: []Violation{{Type: "A"}}},
		{GateName: "g2", Passed: false, Violations: []Violation{{Type: "A"}}},
		{GateName: "g3", Passed: false, Violations: []Violation{{Type: "A"}}},
	})

	omega := mc.Omega()
	expected := 1.0 - 1.0/3.0
	if !almostEqual(omega, expected) {
		t.Fatalf("expected omega=%f, got %f", expected, omega)
	}
}

func TestMetricsCollector_Omega_NoViolations(t *testing.T) {
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: true},
		{GateName: "gate2", Passed: true},
	})

	if omega := mc.Omega(); omega != 0 {
		t.Fatalf("expected omega=0 with no violations, got %f", omega)
	}
}

func TestMetricsCollector_Omega_PartialOverlap(t *testing.T) {
	// gate1 reports {A, B}, gate2 reports {B, C}
	// union = {A, B, C} = 3, sum sizes = 2 + 2 = 4
	// omega = 1 - 3/4 = 0.25
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "A"}, {Type: "B"}}},
		{GateName: "gate2", Passed: false, Violations: []Violation{{Type: "B"}, {Type: "C"}}},
	})

	omega := mc.Omega()
	if !almostEqual(omega, 0.25) {
		t.Fatalf("expected omega=0.25, got %f", omega)
	}
}

func TestMetricsCollector_Omega_AcrossMultipleCases(t *testing.T) {
	// gate1 case1: {A}, case2: {B} => gate1 types = {A,B}
	// gate2 case1: {C}            => gate2 types = {C}
	// union = {A,B,C} = 3, sum = 2 + 1 = 3, omega = 0
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "A"}}},
		{GateName: "gate2", Passed: false, Violations: []Violation{{Type: "C"}}},
	})
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "B"}}},
	})

	omega := mc.Omega()
	if !almostEqual(omega, 0) {
		t.Fatalf("expected omega=0, got %f", omega)
	}
}

// ---------- CoverageMatrix (Gamma) ----------

func TestMetricsCollector_CoverageMatrix_Basic(t *testing.T) {
	mc := NewMetricsCollector()

	// Case 1: gate1 finds "completeness", gate2 finds nothing
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "completeness"}}},
		{GateName: "gate2", Passed: true},
	})
	// Case 2: gate1 finds "completeness" again, gate2 finds "consistency"
	mc.Record([]GateResult{
		{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "completeness"}}},
		{GateName: "gate2", Passed: false, Violations: []Violation{{Type: "consistency"}}},
	})

	gamma := mc.CoverageMatrix()

	// gate1 appeared in 2 cases, found "completeness" in 2 => 2/2 = 1.0
	if g := gamma["gate1"]["completeness"]; !almostEqual(g, 1.0) {
		t.Errorf("gamma[gate1][completeness] = %f, want 1.0", g)
	}

	// gate2 appeared in 2 cases, found "consistency" in 1 => 1/2 = 0.5
	if g := gamma["gate2"]["consistency"]; !almostEqual(g, 0.5) {
		t.Errorf("gamma[gate2][consistency] = %f, want 0.5", g)
	}

	// gate1 never found "consistency" => not in map
	if _, ok := gamma["gate1"]["consistency"]; ok {
		t.Errorf("gamma[gate1][consistency] should not exist")
	}
}

func TestMetricsCollector_CoverageMatrix_IdentifiesBlindSpots(t *testing.T) {
	mc := NewMetricsCollector()

	// Run 10 cases. gate1 always catches "correctness", gate2 never does.
	for i := 0; i < 10; i++ {
		mc.Record([]GateResult{
			{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "correctness"}}},
			{GateName: "gate2", Passed: true},
		})
	}

	gamma := mc.CoverageMatrix()

	if g := gamma["gate1"]["correctness"]; !almostEqual(g, 1.0) {
		t.Errorf("expected gate1 to have 100%% coverage of correctness, got %f", g)
	}

	// gate2 has zero coverage of correctness (blind spot)
	if _, exists := gamma["gate2"]["correctness"]; exists {
		t.Errorf("gate2 should have no coverage entry for correctness (blind spot)")
	}
}

// ---------- CorruptionDensity (Rho) ----------

func TestMetricsCollector_Rho_NecessaryConditionGate(t *testing.T) {
	// A perfect gate: every elimination has violations (rho = 1).
	mc := NewMetricsCollector()
	for i := 0; i < 5; i++ {
		mc.Record([]GateResult{
			{
				GateName:       "strict-gate",
				Passed:         false,
				EliminationSet: true,
				Violations:     []Violation{{Type: "correctness", Description: "bug"}},
			},
		})
	}

	rho := mc.CorruptionDensity("strict-gate")
	if !almostEqual(rho, 1.0) {
		t.Fatalf("expected rho=1.0 for necessary-condition gate, got %f", rho)
	}
}

func TestMetricsCollector_Rho_FalsePositiveGate(t *testing.T) {
	// Gate eliminates 4 cases, but 1 elimination has no violations (false positive).
	// rho = 3/4 = 0.75
	mc := NewMetricsCollector()
	for i := 0; i < 3; i++ {
		mc.Record([]GateResult{
			{GateName: "flaky", Passed: false, EliminationSet: true,
				Violations: []Violation{{Type: "X"}}},
		})
	}
	mc.Record([]GateResult{
		{GateName: "flaky", Passed: false, EliminationSet: true}, // no violations
	})

	rho := mc.CorruptionDensity("flaky")
	if !almostEqual(rho, 0.75) {
		t.Fatalf("expected rho=0.75, got %f", rho)
	}
}

func TestMetricsCollector_Rho_NoEliminations(t *testing.T) {
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "lenient", Passed: true},
	})

	rho := mc.CorruptionDensity("lenient")
	if rho != 0 {
		t.Fatalf("expected rho=0 when no eliminations, got %f", rho)
	}
}

func TestMetricsCollector_Rho_UnknownGate(t *testing.T) {
	mc := NewMetricsCollector()
	rho := mc.CorruptionDensity("nonexistent")
	if rho != 0 {
		t.Fatalf("expected rho=0 for unknown gate, got %f", rho)
	}
}

// ---------- Redundancy ----------

func TestMetricsCollector_Redundancy_FullyRedundant(t *testing.T) {
	// gate1 always fails, but gate2 also always fails.
	// gate1 never has unique failures => redundancy = 1 - 0/N = 1.0
	mc := NewMetricsCollector()
	for i := 0; i < 5; i++ {
		mc.Record([]GateResult{
			{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "X"}}},
			{GateName: "gate2", Passed: false, Violations: []Violation{{Type: "X"}}},
		})
	}

	r := mc.Redundancy("gate1")
	if !almostEqual(r, 1.0) {
		t.Fatalf("expected redundancy=1.0, got %f", r)
	}
}

func TestMetricsCollector_Redundancy_FullyUnique(t *testing.T) {
	// gate1 fails, gate2 passes => gate1 is always unique.
	// redundancy = 1 - N/N = 0
	mc := NewMetricsCollector()
	for i := 0; i < 5; i++ {
		mc.Record([]GateResult{
			{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "X"}}},
			{GateName: "gate2", Passed: true},
		})
	}

	r := mc.Redundancy("gate1")
	if !almostEqual(r, 0) {
		t.Fatalf("expected redundancy=0, got %f", r)
	}
}

func TestMetricsCollector_Redundancy_Partial(t *testing.T) {
	// gate1 fails in 4 cases. In 2 of them gate2 also fails, in 2 only gate1 fails.
	// unique = 2, failures = 4 => redundancy = 1 - 2/4 = 0.5
	mc := NewMetricsCollector()
	for i := 0; i < 2; i++ {
		mc.Record([]GateResult{
			{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "X"}}},
			{GateName: "gate2", Passed: false, Violations: []Violation{{Type: "Y"}}},
		})
	}
	for i := 0; i < 2; i++ {
		mc.Record([]GateResult{
			{GateName: "gate1", Passed: false, Violations: []Violation{{Type: "X"}}},
			{GateName: "gate2", Passed: true},
		})
	}

	r := mc.Redundancy("gate1")
	if !almostEqual(r, 0.5) {
		t.Fatalf("expected redundancy=0.5, got %f", r)
	}
}

func TestMetricsCollector_Redundancy_NeverFailed(t *testing.T) {
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "perfect", Passed: true},
	})

	r := mc.Redundancy("perfect")
	if r != 0 {
		t.Fatalf("expected redundancy=0 for gate that never failed, got %f", r)
	}
}

// ---------- Reset ----------

func TestMetricsCollector_Reset(t *testing.T) {
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "g", Passed: false, Violations: []Violation{{Type: "X"}}},
	})

	mc.Reset()

	if omega := mc.Omega(); omega != 0 {
		t.Fatalf("expected omega=0 after reset, got %f", omega)
	}
	if gamma := mc.CoverageMatrix(); len(gamma) != 0 {
		t.Fatalf("expected empty coverage matrix after reset, got %v", gamma)
	}
	if rho := mc.CorruptionDensity("g"); rho != 0 {
		t.Fatalf("expected rho=0 after reset, got %f", rho)
	}
	if r := mc.Redundancy("g"); r != 0 {
		t.Fatalf("expected redundancy=0 after reset, got %f", r)
	}
}

// ---------- Integration / combined metrics ----------

func TestMetricsCollector_IntegrationScenario(t *testing.T) {
	mc := NewMetricsCollector()

	// Simulate a pipeline with 3 gates over 4 cases.
	// design-gate: catches "completeness" (always fails)
	// code-gate: catches "correctness" (fails case 1,2,3)
	// test-gate: catches "correctness" (fails case 1,2)
	mc.Record([]GateResult{
		{GateName: "design-gate", Passed: false, EliminationSet: true,
			Violations: []Violation{{Type: "completeness"}}},
		{GateName: "code-gate", Passed: false,
			Violations: []Violation{{Type: "correctness"}}},
		{GateName: "test-gate", Passed: false,
			Violations: []Violation{{Type: "correctness"}}},
	})
	mc.Record([]GateResult{
		{GateName: "design-gate", Passed: false, EliminationSet: true,
			Violations: []Violation{{Type: "completeness"}}},
		{GateName: "code-gate", Passed: false,
			Violations: []Violation{{Type: "correctness"}}},
		{GateName: "test-gate", Passed: false,
			Violations: []Violation{{Type: "correctness"}}},
	})
	mc.Record([]GateResult{
		{GateName: "design-gate", Passed: false, EliminationSet: true,
			Violations: []Violation{{Type: "completeness"}}},
		{GateName: "code-gate", Passed: false,
			Violations: []Violation{{Type: "correctness"}}},
		{GateName: "test-gate", Passed: true},
	})
	mc.Record([]GateResult{
		{GateName: "design-gate", Passed: false, EliminationSet: true,
			Violations: []Violation{{Type: "completeness"}}},
		{GateName: "code-gate", Passed: true},
		{GateName: "test-gate", Passed: true},
	})

	// Omega: design-gate={completeness}, code-gate={correctness}, test-gate={correctness}
	// union = {completeness, correctness} = 2, sum = 1 + 1 + 1 = 3
	// omega = 1 - 2/3 ≈ 0.333
	omega := mc.Omega()
	expected := 1.0 - 2.0/3.0
	if !almostEqual(omega, expected) {
		t.Errorf("omega = %f, want %f", omega, expected)
	}

	// Rho for design-gate: 4 eliminations, all with violations => rho = 1.0
	rho := mc.CorruptionDensity("design-gate")
	if !almostEqual(rho, 1.0) {
		t.Errorf("rho(design-gate) = %f, want 1.0", rho)
	}

	// Redundancy for code-gate: fails in cases 1,2,3.
	// In cases 1,2 design-gate also fails => not unique.
	// In case 3 design-gate also fails => not unique.
	// All 3 failures have other gates also failing => redundancy = 1.0
	r := mc.Redundancy("code-gate")
	if !almostEqual(r, 1.0) {
		t.Errorf("redundancy(code-gate) = %f, want 1.0", r)
	}

	// Redundancy for design-gate: fails in all 4 cases.
	// Case 4: only design-gate fails (code & test pass) => 1 unique.
	// redundancy = 1 - 1/4 = 0.75
	rd := mc.Redundancy("design-gate")
	if !almostEqual(rd, 0.75) {
		t.Errorf("redundancy(design-gate) = %f, want 0.75", rd)
	}

	// Coverage matrix checks
	gamma := mc.CoverageMatrix()
	// design-gate: 4 cases, "completeness" in all 4 => 1.0
	if g := gamma["design-gate"]["completeness"]; !almostEqual(g, 1.0) {
		t.Errorf("gamma[design-gate][completeness] = %f, want 1.0", g)
	}
	// code-gate: 4 cases, "correctness" in 3 => 0.75
	if g := gamma["code-gate"]["correctness"]; !almostEqual(g, 0.75) {
		t.Errorf("gamma[code-gate][correctness] = %f, want 0.75", g)
	}
	// test-gate: 4 cases, "correctness" in 2 => 0.5
	if g := gamma["test-gate"]["correctness"]; !almostEqual(g, 0.5) {
		t.Errorf("gamma[test-gate][correctness] = %f, want 0.5", g)
	}
}

// ---------- Regression: latent bugs surfaced during a gofmt sweep ----------

// Bug 1: CoverageMatrix probability must stay bounded [0,1] per the docstring
// contract P(F_k | V_{k,alpha}). The pre-fix code counted total violation
// OCCURRENCES of a type and divided by the number of CASES, so a gate that
// reported the same type multiple times within one case (or appeared in
// multiple results within one case) produced a probability > 1.
func TestMetricsCollector_CoverageMatrix_BoundedWhenTypeRepeatsInOneCase(t *testing.T) {
	mc := NewMetricsCollector()
	// One case, one gate, the SAME violation type reported three times.
	mc.Record([]GateResult{
		{GateName: "g", Passed: false, Violations: []Violation{
			{Type: "completeness"},
			{Type: "completeness"},
			{Type: "completeness"},
		}},
	})

	gamma := mc.CoverageMatrix()
	got := gamma["g"]["completeness"]
	if got < 0 || got > 1 {
		t.Fatalf("gamma probability out of bounds: got %f, want within [0,1]", got)
	}
	// The type was reported in 1 of 1 cases => probability 1.0 (not 3.0).
	if !almostEqual(got, 1.0) {
		t.Fatalf("gamma[g][completeness] = %f, want 1.0 (per-case set membership)", got)
	}
}

// Bug 1 variant: the same gate appearing in MULTIPLE results within a single
// case must still count that case once.
func TestMetricsCollector_CoverageMatrix_BoundedWhenGateRepeatsInOneCase(t *testing.T) {
	mc := NewMetricsCollector()
	mc.Record([]GateResult{
		{GateName: "g", Passed: false, Violations: []Violation{{Type: "depth"}}},
		{GateName: "g", Passed: false, Violations: []Violation{{Type: "depth"}}},
	})
	gamma := mc.CoverageMatrix()
	got := gamma["g"]["depth"]
	if got < 0 || got > 1 {
		t.Fatalf("gamma probability out of bounds: got %f, want within [0,1]", got)
	}
	if !almostEqual(got, 1.0) {
		t.Fatalf("gamma[g][depth] = %f, want 1.0", got)
	}
}

// Bug 2: CorruptionDensity must aggregate per case. A gate emitting multiple
// elimination results for the SAME artifact (case) within one batch must not
// inflate the denominator.
func TestMetricsCollector_CorruptionDensity_PerCaseAggregation(t *testing.T) {
	mc := NewMetricsCollector()
	// One case: the gate emits two elimination results, both corrupt.
	// Per-case semantics => eliminations=1, corruptElims=1 => rho=1.0.
	// The pre-fix per-result count gave eliminations=2, corruptElims=2,
	// still 1.0 here, so add a mixed case to expose the bias.
	mc.Record([]GateResult{
		{GateName: "g", Passed: false, EliminationSet: true, Violations: []Violation{{Type: "x"}}},
		{GateName: "g", Passed: false, EliminationSet: true, Violations: nil}, // no violations
	})
	// Per case: eliminated=true, corrupt=true (one of the two had a
	// violation) => corruptElims=1, eliminations=1 => rho=1.0.
	rho := mc.CorruptionDensity("g")
	if !almostEqual(rho, 1.0) {
		t.Fatalf("rho = %f, want 1.0 (per-case: the case had at least one corrupt elimination)", rho)
	}

	// Second collector: a clean (non-corrupt) elimination case to confirm
	// the per-case denominator counts the case, not the result rows.
	mc2 := NewMetricsCollector()
	mc2.Record([]GateResult{
		{GateName: "g", Passed: false, EliminationSet: true, Violations: nil},
		{GateName: "g", Passed: false, EliminationSet: true, Violations: nil},
	})
	mc2.Record([]GateResult{
		{GateName: "g", Passed: false, EliminationSet: true, Violations: []Violation{{Type: "x"}}},
	})
	// Two cases, one corrupt => rho = 1/2 = 0.5 (NOT 1/3 from per-result).
	if rho2 := mc2.CorruptionDensity("g"); !almostEqual(rho2, 0.5) {
		t.Fatalf("rho2 = %f, want 0.5 (per-case aggregation)", rho2)
	}
}

// Bug 2 (Redundancy): a single other gate failing multiple times within one
// case must count as one "other failure", not several.
func TestMetricsCollector_Redundancy_DedupesOtherGatePerCase(t *testing.T) {
	mc := NewMetricsCollector()
	// One case: target gate fails; one OTHER gate fails twice.
	// The target's failure is NOT unique (another gate also failed),
	// so redundancy = 1 - 0/1 = 1.0.
	mc.Record([]GateResult{
		{GateName: "target", Passed: false},
		{GateName: "other", Passed: false},
		{GateName: "other", Passed: false},
	})
	if r := mc.Redundancy("target"); !almostEqual(r, 1.0) {
		t.Fatalf("redundancy = %f, want 1.0 (failure shared with another gate)", r)
	}
}

// Bug 3: Record must defensively deep-copy the Violations slice so a caller
// that reuses/mutates the slice after Record cannot corrupt recorded data.
func TestMetricsCollector_Record_DeepCopiesViolations(t *testing.T) {
	mc := NewMetricsCollector()
	viol := []Violation{{Type: "completeness"}}
	results := []GateResult{{GateName: "g", Passed: false, Violations: viol}}
	mc.Record(results)

	// Mutate the caller's backing arrays after Record.
	viol[0].Type = "MUTATED"
	results[0].GateName = "MUTATED"

	gamma := mc.CoverageMatrix()
	if _, ok := gamma["MUTATED"]; ok {
		t.Fatal("recorded GateName was corrupted by caller mutation after Record")
	}
	if got := gamma["g"]["completeness"]; !almostEqual(got, 1.0) {
		t.Fatalf("recorded violation type was corrupted by caller mutation: gamma[g][completeness]=%f, want 1.0", got)
	}
	if _, ok := gamma["g"]["MUTATED"]; ok {
		t.Fatal("recorded violation type was corrupted by caller mutation after Record")
	}
}
