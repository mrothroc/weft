package cli

import (
	"strings"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
)

// TestReviewEnvelopeFormatBaseline locks down the CLI review text + JSON
// output shapes. The neutral envelope was extended with source/mode/provider/trust
// metadata so operators can see whether a review came from local deterministic
// gates, cloud gates, or a hybrid path.
func TestReviewEnvelopeFormatBaseline(t *testing.T) {
	// This is the canonical opaque Details envelope produced by the
	// weft-local plugin's ToCoreResult for the baseline fixture. The
	// producer shape is cross-covered by
	// plugins/weft-local/internal/review.TestToCoreResult_CLIBaselineEnvelope.
	const canonicalLocalDesignReviewDetails = `{"source":"local","score":82.5,"disposition":"NEEDS_REVISION","findings":[{"severity":"CRITICAL","category":"Completeness","message":"Missing problem_analysis","recommendation":"Add a problem_analysis section","action_class":"HUMAN_DECISION"},{"severity":"MEDIUM","category":"Code Quality","message":"TODO comment","recommendation":"Resolve TODO","action_class":"AUTO_FIX"}],"summary":""}`
	cr := coreresult.Result{
		Passed:   false,
		GateName: "local-design-review",
		Violations: []coreresult.Violation{
			{Type: "Completeness", Description: "Missing problem_analysis", Severity: "CRITICAL"},
			{Type: "Code Quality", Description: "TODO comment", Severity: "MEDIUM"},
		},
		Details: []byte(canonicalLocalDesignReviewDetails),
	}

	details := decodeReviewEnvelope(cr.Details)
	status := envelopeStatusFromDisposition(details.Disposition, cr.Passed)
	gotText := formatCoreResultText(details, status)
	gotJSON, err := formatCoreResultJSON(details, status)
	if err != nil {
		t.Fatalf("formatCoreResultJSON: %v", err)
	}

	const wantText = `Source: local
Mode: local
Provider: weft-local
Trust: deterministic
Score:  82.5
Result: NEEDS_REVISION

Review Status: NEEDS REVISION

Findings: 1 critical, 1 warning

  1. [CRITICAL] Missing problem_analysis
     Category: Completeness
     Recommendation: Add a problem_analysis section

  2. [MEDIUM] TODO comment
     Category: Code Quality
     Recommendation: Resolve TODO
`
	if gotText != wantText {
		t.Errorf("text output diverged from byte-compat baseline\nwant:\n%s\ngot:\n%s\n",
			wantText, gotText)
	}

	const wantJSON = `{
  "disposition": "NEEDS_REVISION",
  "findings": [
    {
      "severity": "CRITICAL",
      "category": "Completeness",
      "message": "Missing problem_analysis",
      "recommendation": "Add a problem_analysis section",
      "action_class": "HUMAN_DECISION"
    },
    {
      "severity": "MEDIUM",
      "category": "Code Quality",
      "message": "TODO comment",
      "recommendation": "Resolve TODO",
      "action_class": "AUTO_FIX"
    }
  ],
  "mode": "local",
  "provider": "weft-local",
  "review_kind": "",
  "review_source": {
    "source": "local",
    "provider": "weft-local",
    "mode": "local",
    "trust": "deterministic",
    "review_kind": ""
  },
  "score": 82.5,
  "source": "local",
  "status": "needs_revision",
  "trust": "deterministic"
}`
	if strings.TrimSpace(gotJSON) != strings.TrimSpace(wantJSON) {
		t.Errorf("json output diverged from byte-compat baseline\nwant:\n%s\ngot:\n%s\n",
			wantJSON, gotJSON)
	}
}

// envelopeStatusFromDisposition is a tiny test-side helper that derives the
// CLI review status from the envelope: the disposition when present, else
// "approved" or "needs_revision" from Passed.
func envelopeStatusFromDisposition(disposition string, passed bool) string {
	if disposition != "" {
		return dispositionToStatus(disposition)
	}
	if passed {
		return "approved"
	}
	return "needs_revision"
}

// TestFormatCoreResultTextSkipsEmptyHeader confirms that when the rich
// plugin DTO carries no Source / Score / Disposition fields,
// formatCoreResultText must omit the entire header block rather than
// emit "Source: \nScore:  0.0\nResult: \n". Empty-header lines were
// flagged by an earlier code review as MEDIUM correctness clutter.
func TestFormatCoreResultTextSkipsEmptyHeader(t *testing.T) {
	details := reviewEnvelopeDetails{
		// All header fields unset/zero — the legacy emitter would
		// still print "Source: \nScore:  0.0\nResult: \n".
	}
	got := formatCoreResultText(details, "approved")

	for _, banned := range []string{
		"Source: \n",
		"Score:  0.0\n",
		"Result: \n",
	} {
		if strings.Contains(got, banned) {
			t.Errorf("output contains empty-header line %q (expected omitted):\n%s", banned, got)
		}
	}
	// The body must still render — even with no header, the Review
	// Status line and "No findings." footer are required so the CLI
	// output is not empty.
	if !strings.Contains(got, "Review Status: APPROVED") {
		t.Errorf("output missing Review Status line:\n%s", got)
	}
	if !strings.Contains(got, "No findings.") {
		t.Errorf("output missing 'No findings.' footer:\n%s", got)
	}
}

// TestFormatCoreResultTextEmitsPopulatedHeader is the companion: when
// Source / Score / Disposition are populated, the header is still
// emitted verbatim. This guards against an over-eager skip-empty
// change that would also suppress legitimate output.
func TestFormatCoreResultTextEmitsPopulatedHeader(t *testing.T) {
	score := 82.5
	details := reviewEnvelopeDetails{
		Source:      "local",
		Score:       &score,
		Disposition: "NEEDS_REVISION",
	}
	got := formatCoreResultText(details, "needs_revision")

	for _, want := range []string{
		"Source: local\n",
		"Score:  82.5\n",
		"Result: NEEDS_REVISION\n",
		"Review Status: NEEDS REVISION\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing expected header line %q:\n%s", want, got)
		}
	}
}

// TestFormatCoreResultTextRendersExplicitZeroScore is the regression for
// a deploy-review INFO CORRECTNESS finding: the pre-fix
// `details.Score != 0` guard hid the Score line when the reviewer
// legitimately scored a 0.0 (e.g. a hard-fail rubric), so operators
// saw no Score line at all and had no way to distinguish "no score
// returned" from "score is zero". After the fix Score is *float64 —
// nil means missing (header line omitted), non-nil means present
// (header line rendered, including 0.0).
func TestFormatCoreResultTextRendersExplicitZeroScore(t *testing.T) {
	zero := 0.0
	details := reviewEnvelopeDetails{
		Source:      "local",
		Score:       &zero,
		Disposition: "NEEDS_REVISION",
	}
	got := formatCoreResultText(details, "needs_revision")

	if !strings.Contains(got, "Score:  0.0\n") {
		t.Errorf("output missing explicit 0.0 Score line (must render when reviewer set score=0):\n%s", got)
	}
	// And the other header lines are still present.
	for _, want := range []string{
		"Source: local\n",
		"Result: NEEDS_REVISION\n",
		"Review Status: NEEDS REVISION\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing expected header line %q:\n%s", want, got)
		}
	}
}

// TestDecodeReviewEnvelopeDistinguishesMissingFromZeroScore verifies the
// decoder side of the *float64 change. JSON `{"score": 0}` must decode
// to a non-nil pointer (score was explicit); JSON without a "score" key
// must decode to nil (score was absent). This is what lets the text
// renderer keep the empty-header cleanup while still surfacing 0.0
// when a reviewer returns it intentionally.
func TestDecodeReviewEnvelopeDistinguishesMissingFromZeroScore(t *testing.T) {
	gotExplicit := decodeReviewEnvelope([]byte(`{"source":"local","score":0,"disposition":"NEEDS_REVISION"}`))
	if gotExplicit.Score == nil {
		t.Fatalf("explicit score:0 should decode to non-nil *float64, got nil")
	}
	if *gotExplicit.Score != 0 {
		t.Errorf("explicit score:0 should dereference to 0, got %v", *gotExplicit.Score)
	}

	gotMissing := decodeReviewEnvelope([]byte(`{"source":"local","disposition":"NEEDS_REVISION"}`))
	if gotMissing.Score != nil {
		t.Errorf("missing score key should decode to nil *float64, got %v", *gotMissing.Score)
	}
}

// TestFormatCoreResultTextPartialHeader exercises the boundary case
// where only some header fields are set. The skip-empty logic must be
// per-field: a Source-only DTO renders just "Source:" without leaking
// "Score:  0.0" or "Result: ".
func TestFormatCoreResultTextPartialHeader(t *testing.T) {
	details := reviewEnvelopeDetails{
		Source: "local",
		// Score and Disposition deliberately zero/empty.
	}
	got := formatCoreResultText(details, "approved")

	if !strings.Contains(got, "Source: local\n") {
		t.Errorf("output missing populated Source line:\n%s", got)
	}
	for _, banned := range []string{"Score:  0.0\n", "Result: \n"} {
		if strings.Contains(got, banned) {
			t.Errorf("output contains empty-header line %q for partial DTO:\n%s", banned, got)
		}
	}
}
