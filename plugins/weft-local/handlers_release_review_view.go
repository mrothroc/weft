package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/textutil"
)

// The releases get code_review view renders stored release-review evidence for
// agents that read the result on every deploy. It is read-only and additive:
// the release and task_scores fields are untouched.
//
// No repository limit governs this display result. list.max_page_bytes caps
// list/search pages, not a single get result, and the jsonstrict byte caps are
// transport frame limits rather than review-rendering budgets. Version 2
// entries come from the slot's latest release_review_attempts row (including an
// unfinished attempt); Version 1 comes from the latest release-scoped code
// review_results row that still carries evidence_version 1. Version 1 is the
// current production evidence and is deliberately not labelled historical or
// legacy: that label lands with the later provider switch.
const (
	// releaseReviewFindingCap bounds the findings rendered in one section entry.
	releaseReviewFindingCap = 20
	// releaseReviewFindingTextMaxBytes bounds each rendered finding message and
	// recommendation, truncated on a rune boundary by textutil.TruncateUTF8.
	releaseReviewFindingTextMaxBytes = 2048
)

// releaseReviewAttemptsReader is the optional read that exposes the latest
// attempt per reviewer slot. A store that does not implement it, or whose
// implementation reports model.ErrServiceUnavailable, renders an unavailable
// Version 2 section rather than empty rows or a failed get.
type releaseReviewAttemptsReader interface {
	LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error)
}

// releaseCodeReviewView is the additive code_review object on releases get.
// Version 2 lists one entry per reviewer slot; Version 1 carries the latest
// release-scoped version 1 row. A release with no rows renders empty sections.
//
// The versionN_available flags separate "no rows" from "the read could not be
// served": a reader must be able to tell an empty review history from evidence
// that could not be read. An unavailable section is present with
// available=false, a reason and no entries.
type releaseCodeReviewView struct {
	Version2          []releaseReviewerEntry `json:"version2"`
	Version2Available bool                   `json:"version2_available"`
	Version2Reason    string                 `json:"version2_reason,omitempty"`
	Version1          releaseVersion1Entry   `json:"version1"`
	Version1Available bool                   `json:"version1_available"`
	Version1Reason    string                 `json:"version1_reason,omitempty"`
}

// releaseWithCodeReview is the releases get result: the existing release and
// task_scores fields plus the additive code_review object. It wraps
// releaseWithTaskScores rather than changing it so the existing result is
// untouched.
type releaseWithCodeReview struct {
	releaseWithTaskScores
	CodeReview releaseCodeReviewView `json:"code_review"`
}

// releaseReviewerEntry is one Version 2 reviewer slot from its latest attempt.
type releaseReviewerEntry struct {
	EvidenceVersion   int                    `json:"evidence_version"`
	Slot              string                 `json:"slot"`
	ReviewerID        string                 `json:"reviewer_id,omitempty"`
	ReviewerKind      string                 `json:"reviewer_kind,omitempty"`
	Model             string                 `json:"model,omitempty"`
	TrustKind         string                 `json:"trust_kind,omitempty"`
	Disposition       string                 `json:"disposition,omitempty"`
	Reason            string                 `json:"reason,omitempty"`
	Complete          bool                   `json:"complete"`
	Findings          []releaseReviewFinding `json:"findings"`
	FindingsTotal     int                    `json:"findings_total"`
	FindingsTruncated bool                   `json:"findings_truncated"`
	SeverityCounts    map[string]int         `json:"severity_counts"`
}

// releaseVersion1Entry is the latest release-scoped version 1 evidence row.
type releaseVersion1Entry struct {
	EvidenceVersion   int                    `json:"evidence_version"`
	Present           bool                   `json:"present"`
	Verdict           string                 `json:"verdict,omitempty"`
	Findings          []releaseReviewFinding `json:"findings"`
	FindingsTotal     int                    `json:"findings_total"`
	FindingsTruncated bool                   `json:"findings_truncated"`
	SeverityCounts    map[string]int         `json:"severity_counts"`
}

// releaseReviewFinding is one bounded finding with its stored reference.
type releaseReviewFinding struct {
	Severity       string `json:"severity"`
	File           string `json:"file,omitempty"`
	Line           int    `json:"line,omitempty"`
	Message        string `json:"message"`
	Category       string `json:"category,omitempty"`
	Recommendation string `json:"recommendation,omitempty"`
	Ref            string `json:"ref"`
	TextTruncated  bool   `json:"text_truncated,omitempty"`
}

// buildReleaseCodeReview renders the code_review object for one release. It
// never fails on an empty release: absent rows are empty sections. A store that
// is nil, does not expose the attempt read, or reports a read unavailable
// renders an explicit unavailable section instead of empty entries; a genuine
// store failure still surfaces as the get error.
func (p *Plugin) buildReleaseCodeReview(ctx context.Context, releaseID string) (releaseCodeReviewView, error) {
	attemptsUnavailableReason := "release review attempts are unavailable on this store"
	resultsUnavailableReason := "release review results are unavailable on this store"
	view := releaseCodeReviewView{
		Version2:          []releaseReviewerEntry{},
		Version2Available: true,
		Version1: releaseVersion1Entry{
			EvidenceVersion: releasecode.Version,
			Findings:        []releaseReviewFinding{},
			SeverityCounts:  emptySeverityCounts(),
		},
		Version1Available: true,
	}
	if p.store == nil {
		view.Version2Available = false
		view.Version2Reason = attemptsUnavailableReason
		view.Version1Available = false
		view.Version1Reason = resultsUnavailableReason
		return view, nil
	}
	reader, ok := p.store.(releaseReviewAttemptsReader)
	if !ok {
		view.Version2Available = false
		view.Version2Reason = attemptsUnavailableReason
	} else {
		attempts, err := reader.LatestReleaseReviewAttempts(ctx, releaseID)
		switch {
		case errors.Is(err, model.ErrServiceUnavailable):
			view.Version2Available = false
			view.Version2Reason = attemptsUnavailableReason
		case err != nil:
			return view, fmt.Errorf("listing latest release review attempts: %w", err)
		default:
			for _, attempt := range attempts {
				entry, err := p.releaseReviewerEntry(ctx, attempt)
				if err != nil {
					return view, err
				}
				view.Version2 = append(view.Version2, entry)
			}
		}
	}
	v1, err := p.releaseVersion1Entry(ctx, releaseID)
	switch {
	case errors.Is(err, model.ErrServiceUnavailable):
		view.Version1Available = false
		view.Version1Reason = resultsUnavailableReason
	case err != nil:
		return view, err
	default:
		view.Version1 = v1
	}
	return view, nil
}

// releaseReviewerEntry reads one slot's latest attempt and its linked result.
// An attempt with no linked result renders its state as the no-verdict reason.
func (p *Plugin) releaseReviewerEntry(ctx context.Context, attempt model.ReleaseReviewAttempt) (releaseReviewerEntry, error) {
	entry := releaseReviewerEntry{
		EvidenceVersion: releasecode.Version2,
		Slot:            attempt.Slot,
		Findings:        []releaseReviewFinding{},
		SeverityCounts:  emptySeverityCounts(),
	}
	if attempt.ResultID == "" {
		entry.Reason = "no verdict recorded; attempt state " + attempt.State
		return entry, nil
	}
	row, err := p.store.GetReviewResult(ctx, attempt.ResultID)
	if err != nil && !errors.Is(err, model.ErrNotFound) {
		return entry, fmt.Errorf("reading release review result: %w", err)
	}
	if row == nil {
		entry.Reason = "no verdict recorded; attempt result is unavailable"
		return entry, nil
	}
	entry.Findings, entry.FindingsTotal, entry.FindingsTruncated, entry.SeverityCounts =
		boundEvidenceFindings(attempt.Slot, attempt.AttemptID, attempt.ResultID, row.FindingsJSON)
	evidence, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		entry.Reason = "no decodable verdict recorded"
		return entry, nil
	}
	entry.ReviewerID = evidence.ReviewerID
	entry.ReviewerKind = evidence.ReviewerKind
	entry.Model = evidence.Model
	entry.TrustKind = evidence.TrustKind
	entry.Disposition = evidence.Disposition
	entry.Reason = evidence.Reason
	entry.Complete = evidence.Complete
	return entry, nil
}

// releaseVersion1Entry finds the latest release-scoped code review_results row
// that still carries evidence_version 1. Rows are returned newest first; a
// Version 2 row is skipped rather than decoded as Version 1.
func (p *Plugin) releaseVersion1Entry(ctx context.Context, releaseID string) (releaseVersion1Entry, error) {
	entry := releaseVersion1Entry{
		EvidenceVersion: releasecode.Version,
		Findings:        []releaseReviewFinding{},
		SeverityCounts:  emptySeverityCounts(),
	}
	rows, err := p.store.ListReviewResults(ctx, storage.ReviewResultFilter{
		ReleaseID:  releaseID,
		ReviewType: model.ReviewTypeCode,
	})
	if err != nil {
		return entry, fmt.Errorf("listing release review results: %w", err)
	}
	for _, row := range rows {
		evidence, err := releasecode.Decode(row.EvidenceJSON)
		if err != nil || evidence.Version != releasecode.Version {
			continue
		}
		findings, err := releasecode.DecodeFindings(row.ID, row.FindingsJSON)
		if err != nil {
			return entry, fmt.Errorf("decoding version 1 release findings: %w", err)
		}
		entry.Present = true
		entry.Verdict = row.Verdict
		entry.Findings, entry.FindingsTotal, entry.FindingsTruncated, entry.SeverityCounts = boundStoredFindings(findings)
		return entry, nil
	}
	return entry, nil
}

// boundEvidenceFindings decodes a stored Version 2 findings array, counts every
// severity over the full list, and renders at most releaseReviewFindingCap of
// them with reviewer-specific references and bounded text.
func boundEvidenceFindings(slot, attemptID, resultID, findingsJSON string) ([]releaseReviewFinding, int, bool, map[string]int) {
	counts := emptySeverityCounts()
	raw, err := decodeFindingObjects(findingsJSON)
	if err != nil {
		return []releaseReviewFinding{}, 0, false, counts
	}
	for _, object := range raw {
		var f releasecode.EvidenceFinding
		if err := json.Unmarshal(object, &f); err != nil {
			continue
		}
		counts[review.NormalizeSeverity(f.Severity)]++
	}
	total := len(raw)
	out := make([]releaseReviewFinding, 0, min(total, releaseReviewFindingCap))
	for i, object := range raw {
		if i >= releaseReviewFindingCap {
			break
		}
		var f releasecode.EvidenceFinding
		if err := json.Unmarshal(object, &f); err != nil {
			continue
		}
		ref, err := releasecode.EvidenceFindingRef(slot, attemptID, resultID, i+1, object)
		if err != nil {
			ref = ""
		}
		message, messageCut := boundReviewText(f.Message)
		recommendation, recommendationCut := boundReviewText(f.Recommendation)
		category := f.Category
		if category == "" {
			category = releasecode.UncategorizedCategory
		}
		out = append(out, releaseReviewFinding{
			Severity:       review.NormalizeSeverity(f.Severity),
			File:           f.File,
			Line:           f.Line,
			Message:        message,
			Category:       category,
			Recommendation: recommendation,
			Ref:            ref,
			TextTruncated:  messageCut || recommendationCut,
		})
	}
	return out, total, total > releaseReviewFindingCap, counts
}

// boundStoredFindings renders stored Version 1 findings, which already carry
// their result-bound references.
func boundStoredFindings(findings []releasecode.StoredFinding) ([]releaseReviewFinding, int, bool, map[string]int) {
	counts := emptySeverityCounts()
	for _, f := range findings {
		counts[review.NormalizeSeverity(f.Severity)]++
	}
	total := len(findings)
	out := make([]releaseReviewFinding, 0, min(total, releaseReviewFindingCap))
	for i, f := range findings {
		if i >= releaseReviewFindingCap {
			break
		}
		message, messageCut := boundReviewText(f.Message)
		recommendation, recommendationCut := boundReviewText(f.RecommendationText())
		out = append(out, releaseReviewFinding{
			Severity:       review.NormalizeSeverity(f.Severity),
			File:           f.File,
			Line:           f.Line,
			Message:        message,
			Category:       f.Category,
			Recommendation: recommendation,
			Ref:            f.Ref,
			TextTruncated:  messageCut || recommendationCut,
		})
	}
	return out, total, total > releaseReviewFindingCap, counts
}

// decodeFindingObjects returns the raw finding objects from a stored findings
// array, rejecting a non-array or an absent array as no findings.
func decodeFindingObjects(findingsJSON string) ([]json.RawMessage, error) {
	if findingsJSON == "" {
		return []json.RawMessage{}, nil
	}
	var objects []json.RawMessage
	if err := json.Unmarshal([]byte(findingsJSON), &objects); err != nil || objects == nil {
		return nil, fmt.Errorf("findings are not a JSON array")
	}
	return objects, nil
}

// boundReviewText caps one free-text field on a rune boundary and reports
// whether it was cut.
func boundReviewText(s string) (string, bool) {
	cut := textutil.TruncateUTF8(s, releaseReviewFindingTextMaxBytes)
	return cut, cut != s
}

// emptySeverityCounts seeds the canonical severities so the summary shape is
// stable even when a section is empty.
func emptySeverityCounts() map[string]int {
	counts := make(map[string]int, len(review.OrderedSeverities))
	for _, severity := range review.OrderedSeverities {
		counts[severity] = 0
	}
	return counts
}
