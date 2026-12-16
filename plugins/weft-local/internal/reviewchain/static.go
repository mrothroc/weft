package reviewchain

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// StaticReviewerID is the reviewer of record for the deterministic adapter.
const StaticReviewerID = "weft-local-static"

// StaticAdapter wraps StaticGate.EvaluateComplete and ScopedDisposition into a
// deterministic V1 response. A complete pass is a structural success; an
// incomplete evaluation is a retryable no-verdict, never an approval.
type StaticAdapter struct{ Capture func(*codegate.Evaluation) }

func (a StaticAdapter) Review(ctx context.Context, _ ReviewerSpec, req reviewer.Request, files []codegate.CodeFile) reviewer.Outcome {
	evaluation, err := codegate.NewStaticGate().EvaluateComplete(ctx, codegate.CodeInput{Files: files, Focus: req.Focus, Guidance: req.Guidance})
	if err != nil {
		return reviewer.Outcome{Reason: "static evaluation did not complete"}
	}
	if err := evaluation.Validate(len(files)); err != nil {
		return reviewer.Outcome{Reason: "static evaluation did not complete"}
	}
	if a.Capture != nil {
		a.Capture(evaluation)
	}
	score := codegate.Score(evaluation.Findings, codegate.CodeDimensions)
	disposition := codegate.ScopedDisposition(evaluation.Findings, score)
	findings, ok := rosterFindings(evaluation.Findings, files)
	if !ok {
		return reviewer.Outcome{Reason: "static findings could not be attributed to the declared roster"}
	}
	response := reviewer.Response{
		Version:    1,
		InputID:    req.InputID,
		Findings:   findings,
		Summary:    fmt.Sprintf("Static checks completed for %d declared files", len(files)),
		ReviewerID: StaticReviewerID,
		TrustKind:  "deterministic",
	}
	switch disposition {
	case codegate.DispositionNeedsRevision:
		response.Disposition = reviewer.NeedsRevision
	case codegate.DispositionApproved:
		response.Disposition = reviewer.StructuralPassed
	default:
		return reviewer.Outcome{Reason: "static evaluation returned no disposition"}
	}
	raw, err := json.Marshal(response)
	if err != nil {
		return reviewer.Outcome{Reason: "static response could not be encoded"}
	}
	return reviewer.DecodeOutcome(req, reviewer.Success, raw)
}

// rosterFindings converts evaluated findings to the V1 response shape and
// refuses any finding that names no file or a file outside the declared
// roster. The deterministic checks set File at emission; this adapter never
// recovers a path from a finding message.
func rosterFindings(findings []codegate.Finding, files []codegate.CodeFile) ([]reviewer.Finding, bool) {
	roster := make([]string, 0, len(files))
	for _, file := range files {
		if file.Path != "" {
			roster = append(roster, file.Path)
		}
	}
	slices.Sort(roster)
	out := make([]reviewer.Finding, 0, len(findings))
	for _, finding := range findings {
		if finding.File == "" {
			return nil, false
		}
		if _, ok := slices.BinarySearch(roster, finding.File); !ok {
			return nil, false
		}
		out = append(out, reviewer.Finding{
			Severity:       finding.Severity,
			File:           finding.File,
			Message:        finding.Message,
			Category:       finding.Category,
			Recommendation: finding.RecommendationText(),
			Line:           finding.Line,
		})
	}
	return out, true
}
