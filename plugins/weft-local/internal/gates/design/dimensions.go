// Package design provides quality gates for evaluating design documents.
package design

import (
	"strings"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// DefaultThreshold is the minimum score (0-100) for a design to be APPROVED.
// Below this threshold, the disposition is NEEDS_REVISION.
const DefaultThreshold = 70.0

// DesignDimensions defines the scoring dimensions for design quality evaluation.
// Category fields in gate.Finding must match these Name values exactly so the
// scoring system can map findings to their corresponding dimensions. That
// invariant is enforced by TestGuard_EveryRegisteredDesignGateCategoryIsADimension
// in the gates/design facade test package, which derives the dimension names
// from this slice and the gate list from DesignReviewGateFactories.
//
// The weights sum to 1.0. Constraint Coverage funds the Security dimension:
// on the compatibility path with no KB hits both weights are excluded on
// a Security no-hit.
var DesignDimensions = []gate.Dimension{
	{Name: "Completeness", Weight: 0.25},
	{Name: "Trade-off Analysis", Weight: 0.15},
	{Name: "Actionability", Weight: 0.20},
	// Task Alignment is reserved for a future TaskAlignmentGate (release AM,
	// the task-level invariant surface) that checks design-to-task acceptance
	// criteria alignment. The dimension stays in this slice; its weight is not
	// redistributed onto the judged dimensions. Until that gate is registered,
	// coverage accounting excludes it from the ratio and names it on the review
	// result. It does not contribute full score.
	{Name: "Task Alignment", Weight: 0.15},
	{Name: "Depth", Weight: 0.10},
	// KBConstraintGate judges this dimension after a complete search returns
	// eligible decisions. A no-hit or unavailable check earns no weight in the
	// arithmetic compatibility path. Production full design reviews are scoreless.
	// The standalone structural rule leaves the dimension unevaluated.
	{Name: ConstraintCoverageDimension, Weight: 0.10},
	// Security is judged only when SecurityHeuristicGate produces a finding.
	// The keyword heuristic is a narrow floor that almost every design passes,
	// so a clean pass is NOT a judgement: on a no-hit run the gate records a
	// reason and coverage accounting excludes the dimension from BOTH numerator
	// and denominator, leaving every design without a Security finding scored
	// byte-identically to one where this dimension does not exist. It can lower
	// a score; it never adds free credit. Security findings keep Category
	// "Security" so the blocking veto still fires.
	//
	// A Security no-hit also leaves the score unchanged when the same KB
	// outcome is evaluated with the Security dimension omitted.
	{Name: "Security", Weight: 0.05},
}

// IsBlockingDesignFinding returns true for findings that must veto design
// approval regardless of the weighted score. The pipeline-level blocker
// addresses a structural quirk of the scoring algorithm: per-dimension
// penalties are capped at 1.0, so multiple CRITICAL findings concentrated in a
// single low-weight dimension can otherwise leave the overall score above the
// approval threshold.
//
// KB decision
// e12842f6-ba9b-4e65-8995-c5beebaea5c9 widens the blocker to CRITICAL +
// (Completeness OR Security/Compliance OR ESCALATE/HUMAN_DECISION action
// class), while the severity gate stays CRITICAL-only. This stays at parity
// with cloud isBlockingDesignViolation.
func IsBlockingDesignFinding(f gate.Finding) bool {
	if gate.NormalizeSeverity(f.Severity) != "CRITICAL" {
		return false
	}
	return isCompletenessCategory(f.Category) ||
		isSecurityComplianceCategory(f.Category) ||
		isEscalationActionClass(f.ActionClass)
}

func isCompletenessCategory(cat string) bool {
	return strings.EqualFold(strings.TrimSpace(cat), "Completeness")
}

func isSecurityComplianceCategory(cat string) bool {
	norm := strings.Join(strings.Fields(strings.ToLower(cat)), " ")
	// strings.Fields splits on any whitespace and drops empties, so
	// "Security / Compliance" -> "security / compliance"; also collapse
	// spaces directly around the slash so "security / compliance" matches.
	norm = strings.ReplaceAll(norm, " / ", "/")
	switch norm {
	case "security", "security/compliance", "compliance":
		return true
	default:
		return false
	}
}

func isEscalationActionClass(ac string) bool {
	switch strings.ToUpper(strings.TrimSpace(ac)) {
	case "ESCALATE", "HUMAN_DECISION":
		return true
	default:
		return false
	}
}
