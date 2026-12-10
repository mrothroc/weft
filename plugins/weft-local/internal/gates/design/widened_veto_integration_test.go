package design

import (
	"context"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// Integration test for the local design-review pipeline's WIDENED blocking
// veto wired through the real production Pipeline.
//
// WHY THIS TEST EXISTS (the seam no existing test covers):
//
// reviewadapter.RunLocalDesignReview composes the production local pipeline as
//
//	NewPipeline(...).WithBlockingFinding(designgate.IsBlockingDesignFinding)
//
// blocking_characterization_test.go pins the WIDENED predicate's truth table in
// isolation, and designs_review_sideeffects_test.go drives a Pipeline but with a
// HAND-ROLLED NARROW predicate (CRITICAL+Completeness only). Neither proves that the
// real widened predicate, wired into the real Pipeline.WithBlockingFinding mechanics,
// actually flips an otherwise-APPROVED disposition to NEEDS_REVISION for the
// egregious-security / escalate classes the widening added.
//
// This test wires the REAL IsBlockingDesignFinding into a REAL Pipeline alongside a
// test gate that emits a CRITICAL finding in a category that is NOT one of the scoring
// dimensions — so the weighted score stays above the approval threshold and the
// disposition would be APPROVED on score alone. The ONLY thing that can flip it to
// NEEDS_REVISION is the widened blocking veto, which is exactly the behavior
// under test.

// fixedFindingGate is a test gate that emits a caller-supplied finding regardless of
// the artifact, used to inject the egregious-security / escalate finding into the real
// pipeline without depending on the structural gate (which only emits Completeness/Depth).
type fixedFindingGate struct {
	finding gate.Finding
}

func (g fixedFindingGate) Name() string { return "FixedFindingGate" }

func (g fixedFindingGate) Check(_ context.Context, _ DesignInput) ([]gate.Finding, error) {
	return []gate.Finding{g.finding}, nil
}

func TestWidenedVetoWiredThroughRealPipeline(t *testing.T) {
	cases := []struct {
		name    string
		finding gate.Finding
		// wantNeedsRevision is true when the WIDENED veto must block.
		wantNeedsRevision bool
	}{
		{
			name: "critical_security_blocks_despite_passing_score",
			// Category "Security" is NOT a scoring dimension, so it does not penalize the
			// weighted score; the disposition is APPROVED on score alone. The widened veto
			// must override that to NEEDS_REVISION. (Pre-widening: narrow Completeness-only
			// policy would have let this APPROVE.)
			finding: gate.Finding{
				Severity:    "CRITICAL",
				Category:    "Security",
				Message:     "plaintext PII (SSNs, card numbers) in a public S3 bucket; TLS disabled; hardcoded admin key",
				ActionClass: "REVISE",
			},
			wantNeedsRevision: true,
		},
		{
			name: "critical_security_compliance_spaced_blocks",
			finding: gate.Finding{
				Severity: "CRITICAL",
				Category: "Security / Compliance",
				Message:  "stores regulated data without the contractually required controls",
			},
			wantNeedsRevision: true,
		},
		{
			name: "critical_escalate_action_class_blocks",
			finding: gate.Finding{
				Severity:    "CRITICAL",
				Category:    "Design",
				Message:     "tenancy isolation model is undecided and high-risk",
				ActionClass: "ESCALATE",
			},
			wantNeedsRevision: true,
		},
		{
			name: "critical_non_blocking_category_does_not_block",
			// CRITICAL Depth with no escalation is NOT in the widened set; since Depth is
			// also not a scoring dimension here, the disposition stays APPROVED.
			finding: gate.Finding{
				Severity:    "CRITICAL",
				Category:    "Depth",
				Message:     "could use more detail",
				ActionClass: "AUTO_FIX",
			},
			wantNeedsRevision: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Build the pipeline EXACTLY as the production entrypoint does
			// (reviewadapter.RunLocalDesignReview): real dimensions, real threshold,
			// and the REAL widened blocking predicate.
			pipeline := gate.NewPipeline[DesignInput](
				"local",
				DesignDimensions,
				DefaultThreshold,
				fixedFindingGate{finding: tc.finding},
			).WithBlockingFinding(IsBlockingDesignFinding)

			result, err := pipeline.Run(context.Background(), DesignInput{TaskID: "t-veto"})
			if err != nil {
				t.Fatalf("pipeline.Run: %v", err)
			}

			// Precondition: with the injected finding in a non-dimension category the
			// score must be above threshold, so disposition would be APPROVED were it
			// not for the veto. This proves the result below is attributable to the veto.
			if result.Score < DefaultThreshold {
				t.Fatalf("precondition: score %.1f < threshold %.1f — finding penalized the score, "+
					"so this case does not isolate the veto", result.Score, DefaultThreshold)
			}

			if tc.wantNeedsRevision {
				if result.Disposition != gate.DispositionNeedsRevision {
					t.Fatalf("disposition = %q, want %q — widened veto did not block %s (score=%.1f)",
						result.Disposition, gate.DispositionNeedsRevision, tc.name, result.Score)
				}
			} else {
				if result.Disposition != gate.DispositionApproved {
					t.Fatalf("disposition = %q, want %q — non-widened-class finding should not block (score=%.1f)",
						result.Disposition, gate.DispositionApproved, result.Score)
				}
			}

			// Finding bodies must be retrievable on the result regardless of disposition.
			if len(result.Findings) == 0 {
				t.Fatalf("expected the injected finding to be retained, got 0")
			}
			if result.Findings[0].Message == "" {
				t.Fatalf("finding body (Message) is empty; must be retrievable")
			}
		})
	}
}
