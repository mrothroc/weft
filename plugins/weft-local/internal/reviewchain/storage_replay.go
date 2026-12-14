package reviewchain

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// StorageReplay is the storage-backed ReplaySource. An unchanged input for the
// same release, reviewer slot and digest returns the stored verdict without
// invoking the reviewer again. A stored refusal replays; a finalized
// no-verdict row does not (it stays retryable). A newer admission without a
// result blocks older rows because lookup is latest-attempt-only.
type StorageReplay struct {
	Store storage.ReleaseReviewStore
}

func (r StorageReplay) Lookup(req reviewer.Request) (reviewer.Outcome, bool, error) {
	if r.Store == nil {
		return reviewer.Outcome{}, false, errors.New("reviewchain: replay store is not configured")
	}
	result, err := r.Store.FindCompletedReleaseReviewResult(context.Background(), req.ReleaseID, req.Reviewer.ID, req.InputID)
	if err != nil {
		return reviewer.Outcome{}, false, err
	}
	if result == nil {
		return reviewer.Outcome{}, false, nil
	}
	// A no-verdict row is never replayed as a verdict.
	if result.Verdict == model.ReviewVerdictUnableToEvaluate {
		return reviewer.Outcome{}, false, nil
	}
	evidence, err := releasecode.DecodeReviewEvidence(result.EvidenceJSON)
	if err != nil {
		return reviewer.Outcome{}, false, fmt.Errorf("reviewchain: decode stored evidence: %w", err)
	}
	if evidence.RequestSHA256 != req.InputID || evidence.Slot != req.Reviewer.ID {
		return reviewer.Outcome{}, false, nil
	}
	if err := evidence.Validate(req.ProjectID, req.ReleaseID, result.Verdict); err != nil {
		return reviewer.Outcome{}, false, fmt.Errorf("reviewchain: invalid stored evidence: %w", err)
	}
	disposition, err := reviewerDisposition(result.Verdict)
	if err != nil {
		return reviewer.Outcome{}, false, err
	}
	findings := make([]reviewer.Finding, 0, len(evidence.Findings))
	for _, f := range evidence.Findings {
		findings = append(findings, reviewer.Finding{
			Severity:       f.Severity,
			File:           f.File,
			Message:        f.Message,
			Category:       f.Category,
			Recommendation: f.Recommendation,
			Line:           f.Line,
		})
	}
	response := reviewer.Response{
		Version:      1,
		InputID:      req.InputID,
		Disposition:  disposition,
		Findings:     findings,
		Summary:      evidence.Summary,
		ReviewerID:   evidence.ReviewerID,
		TrustKind:    evidence.TrustKind,
		Model:        evidence.Model,
		ReviewerKind: evidence.ReviewerKind,
	}
	return reviewer.Outcome{Verdict: &response}, true, nil
}

func reviewerDisposition(verdict string) (string, error) {
	switch verdict {
	case releasecode.DispositionStructural:
		return reviewer.StructuralPassed, nil
	case releasecode.DispositionApproved:
		return reviewer.Approved, nil
	case releasecode.DispositionNeedsRevision:
		return reviewer.NeedsRevision, nil
	case releasecode.DispositionRejected:
		return reviewer.Rejected, nil
	default:
		return "", fmt.Errorf("reviewchain: unsupported stored verdict %q", verdict)
	}
}
