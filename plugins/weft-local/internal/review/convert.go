package review

import (
	"encoding/json"
	"fmt"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
)

// ToCoreResult serializes a ReviewResult into the domain-neutral
// core/result.Result that any plugin's gate may emit. The full
// ReviewResult rides inside Result.Details as opaque JSON; the neutral
// fields are populated as follows:
//
//   - Passed       = (rr.Disposition == DispositionApproved)
//   - GateName     = the caller-supplied gateName
//   - Reason       = rr.EffectiveSummary() (preserves the in-scope
//     summary fallback)
//   - Violations   = one core/result.Violation per Finding,
//     populated as {Type: f.Category, Description: f.Message,
//     Severity: f.Severity}. Domain-shaped Finding fields
//     (ActionClass, Source, File, Line, Recommendation, TaskID) are
//     intentionally NOT carried on the neutral Violation — they ride
//     in Details only, as required by the neutrality contract.
//
// gateName must be non-empty (it identifies the producing gate to
// downstream observers); an empty string returns an error rather than
// silently producing a nameless result.
func ToCoreResult(rr ReviewResult, gateName string) (coreresult.Result, error) {
	if gateName == "" {
		return coreresult.Result{}, fmt.Errorf("review.ToCoreResult: gateName must be non-empty")
	}

	details, err := json.Marshal(rr)
	if err != nil {
		return coreresult.Result{}, fmt.Errorf("review.ToCoreResult: marshal details: %w", err)
	}

	violations := make([]coreresult.Violation, 0, len(rr.Findings))
	for _, f := range rr.Findings {
		rem := f.Remedy
		if rem == nil || !rem.Valid() {
			rem = remedy.DefaultForGate(gateName)
		}
		violations = append(violations, coreresult.Violation{
			Type:        f.Category,
			Description: f.Message,
			Severity:    f.Severity,
			Remedy:      rem,
		})
	}

	return coreresult.Result{
		Passed:     rr.Disposition == DispositionApproved,
		GateName:   gateName,
		Reason:     rr.EffectiveSummary(),
		Violations: violations,
		Details:    details,
	}, nil
}

// FromCoreResult extracts the embedded ReviewResult from the Details
// payload of a core/result.Result previously produced by
// ToCoreResult (or by a cloud-side equivalent that follows the same
// envelope contract).
//
// Details is the canonical source of truth for the round-trip; the
// neutral Passed/Violations fields are not inspected on the way back
// because they cannot losslessly reconstruct the rich envelope (e.g.
// ActionClass, Source, OutOfScopeConcerns are domain-shaped and ride
// only in Details).
//
// Returns an error when Details is empty or fails to unmarshal, so a
// malformed envelope surfaces immediately rather than silently
// degrading to a zero-value ReviewResult.
func FromCoreResult(cr coreresult.Result) (ReviewResult, error) {
	if len(cr.Details) == 0 {
		return ReviewResult{}, fmt.Errorf("review.FromCoreResult: Details is empty (cannot reconstruct ReviewResult from neutral fields alone)")
	}
	var rr ReviewResult
	if err := json.Unmarshal(cr.Details, &rr); err != nil {
		return ReviewResult{}, fmt.Errorf("review.FromCoreResult: unmarshal details: %w", err)
	}
	if rr.Findings == nil {
		rr.Findings = []Finding{}
	}
	return rr, nil
}
