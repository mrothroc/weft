// Package reviewfixture provides test fixtures for the weft-local review DTOs.
//
// Host tests can author rich review.ReviewResult fixtures and lift them into
// the neutral core result envelope at GateRunner / GateRouter boundaries
// without calling the plugin review conversion helpers from internal/.
package reviewfixture

import (
	coreresult "wefthq.dev/weft/core/result"
	pluginreview "wefthq.dev/weft/plugins/weft-local/review"
)

// ToCoreResult lifts a rich plugin ReviewResult into the neutral envelope.
//
// It is nil-safe and returns nil on conversion error, matching legacy mock
// behavior for invalid fixtures.
func ToCoreResult(gateName string, rr *pluginreview.ReviewResult) *coreresult.Result {
	if rr == nil {
		return nil
	}
	cr, err := pluginreview.ToCoreResult(*rr, gateName)
	if err != nil {
		return nil
	}
	return &cr
}

// FromCoreResult decodes a neutral envelope back into a rich plugin
// ReviewResult, falling back to neutral-field synthesis when Details is empty.
func FromCoreResult(cr *coreresult.Result) *pluginreview.ReviewResult {
	if cr == nil {
		return nil
	}
	if len(cr.Details) > 0 {
		rr, err := pluginreview.FromCoreResult(*cr)
		if err == nil {
			return &rr
		}
	}

	rr := &pluginreview.ReviewResult{
		Source:  cr.GateName,
		Summary: cr.Reason,
	}
	if cr.Passed {
		rr.Disposition = pluginreview.DispositionApproved
	} else {
		rr.Disposition = pluginreview.DispositionNeedsRevision
	}
	for _, v := range cr.Violations {
		rr.Findings = append(rr.Findings, pluginreview.Finding{
			Severity:       v.Severity,
			Category:       v.Type,
			Message:        v.Description,
			Recommendation: new(""),
		})
	}
	return rr
}
