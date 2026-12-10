package weftlocal

import (
	"slices"

	review "wefthq.dev/weft/plugins/weft-local/internal/review"
)

const planReviewLimitation = "Rules check plan structure and recorded planning signals. Feasibility, scope, and the substance of acceptance criteria remain unevaluated."
const codeReviewLimitation = "Rules inspect declared files. They do not build, run tests, or establish correctness or security."

type structuralReviewScope struct {
	Scope            string   `json:"review_scope"`
	Method           string   `json:"review_method"`
	ChecksRun        []string `json:"checks_run"`
	ContentEvaluated bool     `json:"content_evaluated"`
	Limitations      []string `json:"limitations"`
}

func newStructuralReviewScope(names []string, limitation string) structuralReviewScope {
	return structuralReviewScope{
		Scope: "structural", Method: "rule_based", ChecksRun: names, Limitations: []string{limitation},
	}
}

func (s structuralReviewScope) addTo(response map[string]any) {
	response["review_scope"] = s.Scope
	response["review_method"] = s.Method
	response["checks_run"] = s.ChecksRun
	response["content_evaluated"] = s.ContentEvaluated
	response["limitations"] = s.Limitations
}

type structuralReviewReport struct {
	structuralReviewScope
	CheckResults []review.StructuralCheck `json:"check_results"`
	Summary      string                   `json:"summary"`
}

func newStructuralReviewReport(checks []review.StructuralCheck, limitation, summary string) structuralReviewReport {
	names := make([]string, 0, len(checks))
	for _, check := range checks {
		names = append(names, check.Name)
	}
	scope := newStructuralReviewScope(names, limitation)
	for _, check := range checks {
		if !check.Completed && !slices.Contains(scope.Limitations, check.Error) {
			scope.Limitations = append(scope.Limitations, check.Error)
		}
	}
	if slices.ContainsFunc(checks, func(check review.StructuralCheck) bool { return !check.Completed }) {
		summary = "Structural checks were incomplete. Any policy outcome reflects the available checks."
	}
	if checks == nil {
		checks = []review.StructuralCheck{}
	}
	return structuralReviewReport{structuralReviewScope: scope, CheckResults: checks, Summary: summary}
}

func (r structuralReviewReport) addTo(response map[string]any) {
	r.structuralReviewScope.addTo(response)
	response["check_results"] = r.CheckResults
	response["summary"] = r.Summary
}

func structuralPolicySummary(subject, disposition string) string {
	switch disposition {
	case review.DispositionApproved:
		return subject + " met the local structural review policy."
	case review.DispositionNeedsRevision:
		return subject + " requires revision under the local structural review policy."
	default:
		return "The local structural review policy could not be evaluated for " + subject + "."
	}
}
