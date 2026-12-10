package review

import (
	"context"
	"strings"
	"testing"
)

// These tests pin the normalized-severity contract for the review scorer and
// summary. They are the RED arm of the change: on unnormalized code a
// non-canonical severity misses SeverityCost and silently costs zero, and no
// unknown severity is recorded anywhere.

func finding(severity, category string) Finding {
	return Finding{
		Severity:       severity,
		Category:       category,
		Message:        "msg",
		Recommendation: new("rec"),
	}
}

// TestSeverityCostOfNormalizes pins the single lookup helper: it trims and
// upper-cases before indexing, and reports the map miss instead of returning
// an indistinguishable zero.
func TestSeverityCostOfNormalizes(t *testing.T) {
	cases := []struct {
		in    string
		cost  float64
		known bool
	}{
		{"CRITICAL", 1.0, true},
		{" high ", 0.75, true},
		{"medium", 0.5, true},
		{"BOGUS", 0, false},
		{"", 0, false},
		{"WARNING", 0, false},
		{"SUGGESTION", 0, false},
	}
	for _, tc := range cases {
		cost, known := SeverityCostOf(tc.in)
		if known != tc.known {
			t.Errorf("SeverityCostOf(%q) known = %v, want %v", tc.in, known, tc.known)
		}
		if known && cost != tc.cost {
			t.Errorf("SeverityCostOf(%q) cost = %v, want %v", tc.in, cost, tc.cost)
		}
	}
}

// TestWeightedScoreNormalizesSeverity proves a non-canonical severity is priced
// the same as its canonical form and is not free.
func TestWeightedScoreNormalizesSeverity(t *testing.T) {
	dims := []Dimension{{Name: "Quality", Weight: 1.0}}
	cov := Coverage{Evaluated: map[string]bool{"Quality": true}}

	clean, err := ScoreWithCoverage(nil, dims, cov)
	if err != nil {
		t.Fatalf("clean: unexpected error: %v", err)
	}
	canonical, err := ScoreWithCoverage([]Finding{finding("HIGH", "Quality")}, dims, cov)
	if err != nil {
		t.Fatalf("canonical: unexpected error: %v", err)
	}

	for _, raw := range []string{"high", " High ", "hIgH"} {
		got, err := ScoreWithCoverage([]Finding{finding(raw, "Quality")}, dims, cov)
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", raw, err)
		}
		if got.Score != canonical.Score {
			t.Errorf("score(%q) = %v, want %v (same as canonical HIGH)", raw, got.Score, canonical.Score)
		}
		if got.Score >= clean.Score {
			t.Errorf("score(%q) = %v, want strictly less than clean score %v (a miss must not cost zero)", raw, got.Score, clean.Score)
		}
	}
}

// TestUnknownSeverityRecordedWeighted proves an unknown severity is recorded in
// the outcome sentinel list rather than silently costing zero. Assertions are
// on the sentinel, never on a numeric cost.
func TestUnknownSeverityRecordedWeighted(t *testing.T) {
	dims := []Dimension{{Name: "Quality", Weight: 1.0}}
	cov := Coverage{Evaluated: map[string]bool{"Quality": true}}

	outcome, err := ScoreWithCoverage([]Finding{finding("BOGUS", "Quality")}, dims, cov)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(outcome.UnknownSeverities) != 1 || outcome.UnknownSeverities[0] != "BOGUS" {
		t.Fatalf("UnknownSeverities = %v, want [BOGUS]", outcome.UnknownSeverities)
	}
	// Not a free pass: the score must not be the clean maximum.
	if outcome.Score >= 100.0 {
		t.Errorf("score = %v, want < 100 (unknown must not cost zero)", outcome.Score)
	}

	known, err := ScoreWithCoverage([]Finding{finding("CRITICAL", "Quality")}, dims, cov)
	if err != nil {
		t.Fatalf("known: unexpected error: %v", err)
	}
	if len(known.UnknownSeverities) != 0 {
		t.Errorf("canonical severity recorded as unknown: %v", known.UnknownSeverities)
	}
}

// TestUnknownSeverityRecordedSeverityCap proves the severity-cap path records
// unknowns on the outcome too, without changing SeverityCapScore's signature.
func TestUnknownSeverityRecordedSeverityCap(t *testing.T) {
	dims := []Dimension{{Name: "Plan Review", Weight: 1.0, Mode: ScoreModeSeverityCap}}
	cov := Coverage{Evaluated: map[string]bool{"Plan Review": true}}

	outcome, err := ScoreWithCoverage([]Finding{finding("BOGUS", "Plan Review")}, dims, cov)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(outcome.UnknownSeverities) != 1 || outcome.UnknownSeverities[0] != "BOGUS" {
		t.Fatalf("UnknownSeverities = %v, want [BOGUS]", outcome.UnknownSeverities)
	}
	// In cap mode zero means clean/approve, so an unknown must not contribute zero.
	if outcome.Score != SeverityCapBlockingScore {
		t.Errorf("severity-cap score = %v, want %v (fail-safe block)", outcome.Score, SeverityCapBlockingScore)
	}

	known, err := ScoreWithCoverage([]Finding{finding("MEDIUM", "Plan Review")}, dims, cov)
	if err != nil {
		t.Fatalf("known: unexpected error: %v", err)
	}
	if len(known.UnknownSeverities) != 0 {
		t.Errorf("canonical severity recorded as unknown: %v", known.UnknownSeverities)
	}
}

// TestUnknownSeverityRecordedAfterBlocker pins that an unknown is still
// recorded when a blocking severity appears earlier in the set: the scan must
// cover ALL findings, not return at the first CRITICAL/HIGH.
func TestUnknownSeverityRecordedAfterBlocker(t *testing.T) {
	dims := []Dimension{{Name: "Plan Review", Weight: 1.0, Mode: ScoreModeSeverityCap}}
	cov := Coverage{Evaluated: map[string]bool{"Plan Review": true}}

	outcome, err := ScoreWithCoverage([]Finding{
		finding("CRITICAL", "Plan Review"),
		finding("bogus", "Plan Review"),
	}, dims, cov)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(outcome.UnknownSeverities) != 1 || outcome.UnknownSeverities[0] != "bogus" {
		t.Fatalf("UnknownSeverities = %v, want [bogus] (an unknown after a blocker must still be recorded)", outcome.UnknownSeverities)
	}
	if outcome.Score != SeverityCapBlockingScore {
		t.Errorf("severity-cap score = %v, want %v", outcome.Score, SeverityCapBlockingScore)
	}
}

// TestSeverityCapMultipleUnknownsDoNotAccumulate pins that an unknown in cap
// mode behaves exactly like CRITICAL/HIGH: any number of unknowns yields
// SeverityCapBlockingScore (never n x 999), and every distinct unknown is
// recorded.
func TestSeverityCapMultipleUnknownsDoNotAccumulate(t *testing.T) {
	dims := []Dimension{{Name: "Plan Review", Weight: 1.0, Mode: ScoreModeSeverityCap}}
	cov := Coverage{Evaluated: map[string]bool{"Plan Review": true}}

	outcome, err := ScoreWithCoverage([]Finding{
		finding("bogus", "Plan Review"),
		finding("other", "Plan Review"),
	}, dims, cov)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if outcome.Score != SeverityCapBlockingScore {
		t.Errorf("severity-cap score = %v, want exactly %v (unknowns must not accumulate)", outcome.Score, SeverityCapBlockingScore)
	}
	if len(outcome.UnknownSeverities) != 2 || outcome.UnknownSeverities[0] != "bogus" || outcome.UnknownSeverities[1] != "other" {
		t.Fatalf("UnknownSeverities = %v, want [bogus other]", outcome.UnknownSeverities)
	}
}

// TestFailSafeSeverityCostIsTableMaximum pins that the fail-safe cost is the
// literal maximum in SeverityCost, so it cannot silently become zero if a key
// the code depended on were removed.
func TestFailSafeSeverityCostIsTableMaximum(t *testing.T) {
	max := 0.0
	for _, c := range SeverityCost {
		if c > max {
			max = c
		}
	}
	if failSafeSeverityCost != max {
		t.Errorf("failSafeSeverityCost = %v, want the table maximum %v", failSafeSeverityCost, max)
	}
	if max <= 0 {
		t.Fatalf("SeverityCost table maximum is %v; the fail-safe cost would be a zero-cost miss", max)
	}
}

// TestEmptySeverityIsUnknown pins that the empty severity is a miss, not a free
// finding, while canonical severities are not misses.
func TestEmptySeverityIsUnknown(t *testing.T) {
	dims := []Dimension{{Name: "Quality", Weight: 1.0}}
	cov := Coverage{Evaluated: map[string]bool{"Quality": true}}

	outcome, err := ScoreWithCoverage([]Finding{finding("", "Quality")}, dims, cov)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(outcome.UnknownSeverities) != 1 {
		t.Fatalf("empty severity UnknownSeverities = %v, want one entry", outcome.UnknownSeverities)
	}

	for _, sev := range OrderedSeverities {
		outcome, err := ScoreWithCoverage([]Finding{finding(sev, "Quality")}, dims, cov)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", sev, err)
		}
		if len(outcome.UnknownSeverities) != 0 {
			t.Errorf("canonical %s recorded as unknown: %v", sev, outcome.UnknownSeverities)
		}
	}
}

// TestBuildPipelineSummaryNormalizesCounts proves the summary keys counts by
// normalized severity, keeps the canonical text byte-identical, and surfaces
// unknowns visibly.
func TestBuildPipelineSummaryNormalizesCounts(t *testing.T) {
	canonical := buildPipelineSummary([]Finding{finding("HIGH", "Quality")}, 75.0, DispositionApproved, nil, nil)
	if canonical != "1 findings: 1 high. Score: 75.0. APPROVED" {
		t.Fatalf("canonical summary = %q, want the today-identical text", canonical)
	}

	for _, raw := range []string{"high", " High "} {
		got := buildPipelineSummary([]Finding{finding(raw, "Quality")}, 75.0, DispositionApproved, nil, nil)
		if got != canonical {
			t.Errorf("summary(%q) = %q, want %q", raw, got, canonical)
		}
	}

	unknown := buildPipelineSummary([]Finding{finding("BOGUS", "Quality")}, 75.0, DispositionApproved, nil, []string{"BOGUS"})
	if !strings.Contains(strings.ToLower(unknown), "unknown") {
		t.Errorf("summary for unknown severity = %q, want a visible unknown note", unknown)
	}
	if !strings.Contains(unknown, "BOGUS") {
		t.Errorf("summary for unknown severity = %q, want the raw severity named", unknown)
	}
}

// TestBuildPipelineSummaryOmitsEmptyPartsSegment covers the all-unknown case:
// when no canonical bucket can be named the ": <parts>" segment is omitted
// entirely instead of leaving a dangling colon, while the unknown note still
// names the findings.
func TestBuildPipelineSummaryOmitsEmptyPartsSegment(t *testing.T) {
	got := buildPipelineSummary(
		[]Finding{finding("BOGUS", "Quality")}, 25.0, DispositionNeedsRevision, nil, []string{"BOGUS"})
	want := "1 findings. Score: 25.0. NEEDS_REVISION Unknown severities (priced fail-safe): \"BOGUS\"."
	if got != want {
		t.Fatalf("all-unknown summary =\n  %q\nwant\n  %q", got, want)
	}
}

// TestBuildPipelineSummaryAllUnknownViaScorer ties the exact summary string to a
// real ScoreWithCoverage run, so the all-unknown path is asserted end to end.
func TestBuildPipelineSummaryAllUnknownViaScorer(t *testing.T) {
	dims := []Dimension{{Name: "Quality", Weight: 1.0}}
	cov := Coverage{Evaluated: map[string]bool{"Quality": true}}
	findings := []Finding{finding("BOGUS", "Quality"), finding("nonsense", "Quality")}

	outcome, err := ScoreWithCoverage(findings, dims, cov)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := buildPipelineSummary(findings, outcome.Score, DispositionNeedsRevision, nil, outcome.UnknownSeverities)
	want := "2 findings. Score: 0.0. NEEDS_REVISION Unknown severities (priced fail-safe): \"BOGUS\", \"nonsense\"."
	if got != want {
		t.Fatalf("all-unknown summary =\n  %q\nwant\n  %q", got, want)
	}
}

// runFakeGate emits fixed findings so Pipeline.Run can be driven in a test.
type runFakeGate struct{ findings []Finding }

func (g *runFakeGate) Name() string { return "fake" }

func (g *runFakeGate) Check(context.Context, struct{}) ([]Finding, error) {
	return g.findings, nil
}

// TestPipelineRunSurfacesUnknownSeverities proves the unknown reaches the
// ReviewResult a consumer sees, not just an internal struct.
func TestPipelineRunSurfacesUnknownSeverities(t *testing.T) {
	p := NewPipeline[struct{}](
		"local",
		[]Dimension{{Name: "Quality", Weight: 1.0}},
		70.0,
		&runFakeGate{findings: []Finding{finding("BOGUS", "Quality")}},
	)
	rr, err := p.Run(context.Background(), struct{}{})
	if err != nil {
		t.Fatalf("Run: unexpected error: %v", err)
	}
	if len(rr.UnknownSeverities) != 1 || rr.UnknownSeverities[0] != "BOGUS" {
		t.Fatalf("ReviewResult.UnknownSeverities = %v, want [BOGUS]", rr.UnknownSeverities)
	}
	if len(rr.Findings) != 1 || rr.Findings[0].Severity != "CRITICAL" {
		t.Errorf("unknown severity must emit the fail-safe CRITICAL value: %+v", rr.Findings)
	}
	if !strings.Contains(strings.ToLower(rr.Summary), "unknown") {
		t.Errorf("ReviewResult.Summary = %q, want a visible unknown note", rr.Summary)
	}
}
