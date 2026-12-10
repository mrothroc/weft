package authorship

import "sort"

// conformance.go makes the cross-plugin suite STRUCTURALLY non-vacuous.
//
// # The defect this exists to prevent
//
// The suite is the only forcing function keeping weft-local and the cloud
// plugin agreeing on ADR 0001. It protects the guarantee exactly as long as
// BOTH plugins keep actually EXECUTING it, and it protects nothing the moment
// one plugin's suite passes while running zero cases, or a subset.
//
// That is not hypothetical. "A check that passes without evaluating its
// subject" is a measured, repeated defect in this codebase: a lint that reports
// "0 packages selected" and exits 0; a target that COMPILES tagged suites and
// executes nothing, which hid a red test for 132 days; and a Go package-level
// `ok` that covers an all-skipped package identically to a fully-executed one.
//
// # Why moving the loop is the fix
//
// Each plugin previously hand-rolled `for _, c := range Cases()`, then asserted
// afterwards that it had run them all. The party that could skip cases was the
// same party whose guard would have caught the skip, and that guard lived in
// the same file as the skip. Inverting ownership — the CONTRACT runs the loop,
// the plugin supplies only a per-case evaluator — means a plugin never sees the
// iteration and therefore cannot run a subset. Making a subset run now requires
// editing this shared, vendored file, which surfaces in BOTH repositories'
// diffs rather than in one plugin's test file.
//
// # Why an interface instead of importing "testing"
//
// This package is vendored by downstream consumers and is deliberately stdlib-only, so
// that it drags neither test machinery nor flag registration into a production
// build graph. ConformanceT is a four-method interface satisfying the driver's
// needs with zero imports; each plugin supplies a small adapter over *testing.T.

// ConformanceT is the minimal subtest surface RunConformance needs. It mirrors
// the subset of *testing.T the driver uses, as an interface, so this package
// never imports "testing".
type ConformanceT interface {
	Helper()
	Run(name string, f func(ConformanceT)) bool
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// Verdict is one case's observed decision, in the form that is comparable
// ACROSS plugins.
//
// Reason is deliberately excluded. It is operator-facing prose that can
// legitimately differ in whitespace across substrates, so diffing it would
// manufacture false divergence. Message DISTINGUISHABILITY — the property that
// actually matters, and the one an operator depends on to tell UNDETERMINED
// from a real MISMATCH — is pinned per case by WantReasonContains inside the
// driver, where it cannot be skipped.
type Verdict struct {
	Outcome Outcome
	Allow   bool
}

// RunConformance executes EVERY case in Cases() against eval, one subtest per
// case ID, asserts each against its expectation, and returns the per-ID verdict
// map for cross-plugin comparison.
//
// It fails closed in three ways, all of them here rather than in each plugin:
//
//  1. An EMPTY table is fatal. A zero-case green is unreachable.
//  2. A nil evaluator is fatal, rather than silently producing zero verdicts.
//  3. After the loop, the set of case IDs actually executed is compared to
//     CaseIDs() and every missing ID is NAMED.
//
// (3) is redundant while the driver owns the loop, and that is deliberate. It
// is the only MUTATABLE TARGET that can demonstrate the completeness property
// still holds — a guard nobody has watched fail is not a proven guard — and it
// survives any future refactor that reintroduces an early return in the loop.
func RunConformance(t ConformanceT, eval func(Evidence) Result) map[string]Verdict {
	t.Helper()

	cases := Cases()
	if len(cases) == 0 {
		t.Fatalf("the conformance table is empty; the suite would vacuously pass in every plugin")
		return nil
	}
	if eval == nil {
		t.Fatalf("RunConformance received a nil evaluator; it would report a green run having evaluated nothing")
		return nil
	}

	verdicts := make(map[string]Verdict, len(cases))
	for _, c := range cases {
		c := c
		t.Run(c.ID, func(st ConformanceT) {
			st.Helper()
			got := eval(c.Evidence)
			verdicts[c.ID] = Verdict{Outcome: got.Outcome, Allow: got.Allow}

			if got.Outcome != c.WantOutcome {
				st.Errorf("case %s: Outcome = %q, want %q\ncase intent: %s\nreason: %s",
					c.ID, got.Outcome, c.WantOutcome, c.Why, got.Reason)
			}
			if got.Allow != c.WantAllow {
				st.Errorf("case %s: Allow = %v, want %v\ncase intent: %s\nreason: %s",
					c.ID, got.Allow, c.WantAllow, c.Why, got.Reason)
			}
			if got.Reason == "" {
				st.Errorf("case %s: Reason is empty; every outcome must be explainable to an operator", c.ID)
			}
			if c.WantReasonContains != "" && !contains(got.Reason, c.WantReasonContains) {
				st.Errorf("case %s: Reason does not contain %q\ngot: %s", c.ID, c.WantReasonContains, got.Reason)
			}
		})
	}

	for _, id := range CaseIDs() {
		if _, ran := verdicts[id]; !ran {
			t.Errorf("conformance case %q was never executed; a suite that skips cases is not a suite", id)
		}
	}
	return verdicts
}

// ExpectedVerdicts is the CANONICAL per-ID verdict map: the decision the table
// itself specifies, independent of any plugin.
//
// It is what each plugin's RunConformance result is diffed against, and it is
// why cross-plugin parity is a property rather than a coincidence. Two plugins
// that each match this map cannot disagree with each other, so parity does not
// depend on anyone remembering to compare the two plugins directly — which is
// good, because they run in different processes in different repositories and
// no single test can see both.
func ExpectedVerdicts() map[string]Verdict {
	cases := Cases()
	out := make(map[string]Verdict, len(cases))
	for _, c := range cases {
		out[c.ID] = Verdict{Outcome: c.WantOutcome, Allow: c.WantAllow}
	}
	return out
}

// DiffVerdicts reports per-ID differences between two plugins' verdict maps,
// including IDs present in one side and MISSING from the other.
//
// The missing-ID case is the important one and is easy to leave out: it is
// vacuity at the COMPARISON layer. Two maps that never overlap have no
// differing entries, so a diff that only walked the intersection would report
// agreement between two plugins that share no evidence at all.
//
// Returns nil when the two agree. The result is sorted so callers get stable
// output.
func DiffVerdicts(left, right map[string]Verdict) []string {
	ids := make(map[string]bool, len(left)+len(right))
	for id := range left {
		ids[id] = true
	}
	for id := range right {
		ids[id] = true
	}

	var diffs []string
	for id := range ids {
		l, inLeft := left[id]
		r, inRight := right[id]
		switch {
		case !inLeft:
			diffs = append(diffs, "case "+id+": missing from the left plugin's verdicts")
		case !inRight:
			diffs = append(diffs, "case "+id+": missing from the right plugin's verdicts")
		case l != r:
			diffs = append(diffs, "case "+id+": left="+verdictString(l)+" right="+verdictString(r))
		}
	}
	sort.Strings(diffs)
	return diffs
}

func verdictString(v Verdict) string {
	if v.Allow {
		return string(v.Outcome) + "/allow"
	}
	return string(v.Outcome) + "/refuse"
}

// contains is a local substring check so this package keeps its stdlib-only,
// zero-import-beyond-sort posture consistent with the rest of the file.
func contains(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
