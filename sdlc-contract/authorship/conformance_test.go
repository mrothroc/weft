package authorship

import (
	"strings"
	"testing"
)

// fakeConformanceT records what the driver did, so the driver's own failure
// behaviour can be asserted instead of assumed.
//
// This fake is the reason the driver can be trusted: a driver whose Errorf
// paths nobody has watched fire is a guard nobody has watched fail.
type fakeConformanceT struct {
	ran    []string
	errors []string
	fatals []string
	// stop models t.Fatalf's control flow well enough for the driver, which
	// returns immediately after its Fatalf calls.
	stop bool
}

func (f *fakeConformanceT) Helper() {}

func (f *fakeConformanceT) Run(name string, fn func(ConformanceT)) bool {
	f.ran = append(f.ran, name)
	sub := &fakeConformanceT{}
	fn(sub)
	f.errors = append(f.errors, sub.errors...)
	f.fatals = append(f.fatals, sub.fatals...)
	return len(sub.errors) == 0 && len(sub.fatals) == 0
}

func (f *fakeConformanceT) Errorf(format string, args ...any) {
	f.errors = append(f.errors, sprintf(format, args...))
}

func (f *fakeConformanceT) Fatalf(format string, args ...any) {
	f.fatals = append(f.fatals, sprintf(format, args...))
	f.stop = true
}

func sprintf(format string, args ...any) string {
	// The driver's messages are asserted by substring, so a cheap join is
	// enough and keeps this fake free of fmt-verb coupling.
	out := format
	for range args {
		out += " "
	}
	for _, a := range args {
		if s, ok := a.(string); ok {
			out += s + " "
		}
	}
	return out
}

func (f *fakeConformanceT) joinedErrors() string { return strings.Join(f.errors, "\n") }
func (f *fakeConformanceT) joinedFatals() string { return strings.Join(f.fatals, "\n") }

// TestRunConformanceExecutesEveryCase pins the property the whole design turns
// on: the driver, not the plugin, decides how many cases run.
func TestRunConformanceExecutesEveryCase(t *testing.T) {
	ft := &fakeConformanceT{}
	verdicts := RunConformance(ft, Evaluate)

	if len(ft.fatals) != 0 {
		t.Fatalf("unexpected fatal: %s", ft.joinedFatals())
	}
	if len(ft.errors) != 0 {
		t.Fatalf("the reference implementation failed its own table: %s", ft.joinedErrors())
	}

	want := CaseIDs()
	if len(ft.ran) != len(want) {
		t.Fatalf("driver ran %d subtests, want %d", len(ft.ran), len(want))
	}
	// Assert by NAME, not by count. A count alone would pass if the driver ran
	// the same case twelve times.
	ranByName := make(map[string]bool, len(ft.ran))
	for _, n := range ft.ran {
		ranByName[n] = true
	}
	for _, id := range want {
		if !ranByName[id] {
			t.Errorf("case %q was not run as a subtest", id)
		}
		if _, ok := verdicts[id]; !ok {
			t.Errorf("case %q produced no verdict", id)
		}
	}
}

// TestRunConformanceRejectsANilEvaluator pins that a plugin cannot obtain a
// green run having evaluated nothing.
func TestRunConformanceRejectsANilEvaluator(t *testing.T) {
	ft := &fakeConformanceT{}
	RunConformance(ft, nil)
	if len(ft.fatals) == 0 {
		t.Fatal("a nil evaluator did not fail the run")
	}
	if !strings.Contains(ft.joinedFatals(), "nil evaluator") {
		t.Errorf("fatal does not name the nil evaluator: %s", ft.joinedFatals())
	}
}

// TestRunConformanceReportsAWrongVerdictByCaseID pins that a disagreeing plugin
// is not merely failed but NAMED, so a cross-plugin divergence is diagnosable
// from the failure output alone.
func TestRunConformanceReportsAWrongVerdictByCaseID(t *testing.T) {
	ft := &fakeConformanceT{}
	RunConformance(ft, func(ev Evidence) Result {
		// A plugin that admits everything: the shape of a degraded enforcement.
		return Result{Outcome: OutcomeMatch, Allow: true, Reason: "everything is fine"}
	})
	if len(ft.errors) == 0 {
		t.Fatal("an always-allow evaluator passed the conformance table")
	}
	joined := ft.joinedErrors()
	if !strings.Contains(joined, "different-agent-claims-without-waiver") {
		t.Errorf("failure output does not name the violated case: %s", joined)
	}
}

// TestRunConformanceEnforcesMessageDistinguishability pins that
// WantReasonContains is checked inside the driver, so a plugin cannot pass by
// emitting one opaque message for two different conditions — the exact defect
// family this work exists to eliminate.
func TestRunConformanceEnforcesMessageDistinguishability(t *testing.T) {
	ft := &fakeConformanceT{}
	RunConformance(ft, func(ev Evidence) Result {
		got := Evaluate(ev)
		got.Reason = "refused" // correct verdict, useless message
		return got
	})
	if len(ft.errors) == 0 {
		t.Fatal("a correct-verdict/opaque-message evaluator passed")
	}
	if !strings.Contains(ft.joinedErrors(), "does not contain") {
		t.Errorf("failure output does not identify the message defect: %s", ft.joinedErrors())
	}
}

// TestDiffVerdictsFiresOnDivergence is the point of DiffVerdicts existing at
// all: a comparison that has only ever been seen AGREEING is not a proven
// comparison. Each divergence shape is exercised in its failing direction.
func TestDiffVerdictsFiresOnDivergence(t *testing.T) {
	base := map[string]Verdict{
		"a": {Outcome: OutcomeMatch, Allow: true},
		"b": {Outcome: OutcomeMismatch, Allow: false},
	}

	t.Run("identical maps agree", func(t *testing.T) {
		same := map[string]Verdict{
			"a": {Outcome: OutcomeMatch, Allow: true},
			"b": {Outcome: OutcomeMismatch, Allow: false},
		}
		if diffs := DiffVerdicts(base, same); len(diffs) != 0 {
			t.Fatalf("identical verdicts reported as different: %v", diffs)
		}
	})

	t.Run("differing outcome is named", func(t *testing.T) {
		other := map[string]Verdict{
			"a": {Outcome: OutcomeMatch, Allow: true},
			"b": {Outcome: OutcomeUndetermined, Allow: false},
		}
		diffs := DiffVerdicts(base, other)
		if len(diffs) != 1 || !strings.Contains(diffs[0], "case b") {
			t.Fatalf("differing outcome not reported for case b: %v", diffs)
		}
	})

	t.Run("differing allow is named", func(t *testing.T) {
		other := map[string]Verdict{
			"a": {Outcome: OutcomeMatch, Allow: true},
			"b": {Outcome: OutcomeMismatch, Allow: true},
		}
		diffs := DiffVerdicts(base, other)
		if len(diffs) != 1 || !strings.Contains(diffs[0], "case b") {
			t.Fatalf("differing Allow not reported for case b: %v", diffs)
		}
	})

	// VACUITY AT THE COMPARISON LAYER. A diff that walked only the
	// intersection would report agreement between two plugins that share no
	// cases at all — two vacuous suites "agreeing".
	t.Run("an id missing from one side is named", func(t *testing.T) {
		short := map[string]Verdict{"a": {Outcome: OutcomeMatch, Allow: true}}
		diffs := DiffVerdicts(base, short)
		if len(diffs) != 1 || !strings.Contains(diffs[0], "missing from the right") {
			t.Fatalf("a missing case id was not reported: %v", diffs)
		}
		diffs = DiffVerdicts(short, base)
		if len(diffs) != 1 || !strings.Contains(diffs[0], "missing from the left") {
			t.Fatalf("a missing case id was not reported in the other direction: %v", diffs)
		}
	})

	t.Run("two empty maps do not read as agreement about anything", func(t *testing.T) {
		// Documented, asserted behaviour: DiffVerdicts alone cannot detect that
		// BOTH sides are vacuous, because there is nothing to compare. That is
		// why RunConformance — not the diff — is what makes vacuity impossible,
		// and why callers must assert their map size against CaseIDs().
		if diffs := DiffVerdicts(nil, nil); len(diffs) != 0 {
			t.Fatalf("two empty maps produced diffs: %v", diffs)
		}
	})
}

// TestExpectedVerdictsMatchesTheReferenceImplementation ties the canonical map
// to Evaluate. If the table's declared expectations and the reference
// implementation ever disagree, every plugin would be diffed against a map the
// contract itself does not produce — a "reference" that is not a reference.
func TestExpectedVerdictsMatchesTheReferenceImplementation(t *testing.T) {
	ft := &fakeConformanceT{}
	actual := RunConformance(ft, Evaluate)
	if len(ft.errors) != 0 || len(ft.fatals) != 0 {
		t.Fatalf("reference run failed: %s %s", ft.joinedErrors(), ft.joinedFatals())
	}
	if diffs := DiffVerdicts(actual, ExpectedVerdicts()); len(diffs) != 0 {
		t.Fatalf("the declared table verdicts and Evaluate disagree:\n  %s", strings.Join(diffs, "\n  "))
	}
	if len(ExpectedVerdicts()) != len(CaseIDs()) {
		t.Fatalf("ExpectedVerdicts has %d entries for %d cases", len(ExpectedVerdicts()), len(CaseIDs()))
	}
}
