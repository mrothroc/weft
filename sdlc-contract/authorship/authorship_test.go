package authorship

import (
	"strings"
	"testing"
)

// TestEvaluateSatisfiesEveryConformanceCase is the reference run of the
// shared table. Each plugin runs the SAME table against its own
// implementation; if this one and a plugin's disagree, the plugin is wrong.
func TestEvaluateSatisfiesEveryConformanceCase(t *testing.T) {
	executed := make(map[string]bool)
	for _, c := range Cases() {
		t.Run(c.ID, func(t *testing.T) {
			got := Evaluate(c.Evidence)
			if got.Outcome != c.WantOutcome {
				t.Errorf("Outcome = %q, want %q\ncase intent: %s\nreason: %s",
					got.Outcome, c.WantOutcome, c.Why, got.Reason)
			}
			if got.Allow != c.WantAllow {
				t.Errorf("Allow = %v, want %v\ncase intent: %s\nreason: %s",
					got.Allow, c.WantAllow, c.Why, got.Reason)
			}
			if c.WantReasonContains != "" && !strings.Contains(got.Reason, c.WantReasonContains) {
				t.Errorf("Reason does not contain %q\ngot: %s", c.WantReasonContains, got.Reason)
			}
			if got.Reason == "" {
				t.Error("Reason is empty; every outcome must be explainable to an operator")
			}
		})
		executed[c.ID] = true
	}

	for _, id := range CaseIDs() {
		if !executed[id] {
			t.Errorf("case %q was never executed", id)
		}
	}
}

// TestCaseIDsAreUniqueAndStable guards the table itself. Duplicate IDs would
// let a plugin's coverage assertion pass while a case went unrun.
func TestCaseIDsAreUniqueAndStable(t *testing.T) {
	seen := make(map[string]bool)
	for _, id := range CaseIDs() {
		if id == "" {
			t.Error("a case has an empty ID; IDs are referenced by conformance failures")
		}
		if seen[id] {
			t.Errorf("duplicate case ID %q", id)
		}
		seen[id] = true
	}
	if len(seen) == 0 {
		t.Fatal("Cases() is empty; the conformance suite would vacuously pass in every plugin")
	}
}

// TestCasesReturnsAFreshCopy pins the isolation property the doc comment
// promises: one plugin's run must not be able to corrupt another's table.
func TestCasesReturnsAFreshCopy(t *testing.T) {
	first := Cases()
	if len(first) == 0 {
		t.Fatal("Cases() is empty")
	}
	first[0].WantOutcome = "TAMPERED"
	first[0].Evidence.DesignAuthor = "tampered"

	second := Cases()
	if second[0].WantOutcome == "TAMPERED" || second[0].Evidence.DesignAuthor == "tampered" {
		t.Fatal("Cases() returned shared backing state; a mutating caller can corrupt another plugin's conformance run")
	}
}

// TestUndeterminedAndMismatchReasonsAreDistinguishable states the visibility requirement
// as an assertion rather than a hope. Both outcomes involve a claimant who is
// not the recorded author, so a lazy implementation would emit one message for
// both — which is exactly the opaque-refusal defect being eliminated.
func TestUndeterminedAndMismatchReasonsAreDistinguishable(t *testing.T) {
	undetermined := Evaluate(Evidence{
		TaskID: "T", ApprovedDesignExists: true, DesignAuthor: "", Claimant: "agent-b",
	})
	mismatch := Evaluate(Evidence{
		TaskID: "T", ApprovedDesignExists: true, DesignAuthor: "agent-a", Claimant: "agent-b",
	})

	if undetermined.Outcome == mismatch.Outcome {
		t.Fatalf("both classified as %q", undetermined.Outcome)
	}
	if undetermined.Reason == mismatch.Reason {
		t.Fatalf("identical reason text for two different conditions: %s", undetermined.Reason)
	}
	if undetermined.Allow == mismatch.Allow {
		t.Fatalf("both decided Allow=%v; the two conditions must diverge in outcome", undetermined.Allow)
	}
}

// TestZeroEvidenceIsNotSilentlyAllowedAsVerified pins the caller contract the
// package doc warns about: zero-valued Evidence must NOT read as "authorship
// verified". It reads as NOT_APPLICABLE, which is honest, and callers whose
// store is unavailable must fail closed BEFORE calling Evaluate rather than
// passing a zero value and inheriting an allow.
func TestZeroEvidenceIsNotSilentlyAllowedAsVerified(t *testing.T) {
	got := Evaluate(Evidence{})
	if got.Outcome == OutcomeMatch {
		t.Fatal("zero Evidence reported MATCH; that would claim authorship was verified when nothing was checked")
	}
	if got.Outcome != OutcomeNotApplicable {
		t.Fatalf("Outcome = %q, want %q", got.Outcome, OutcomeNotApplicable)
	}
}
