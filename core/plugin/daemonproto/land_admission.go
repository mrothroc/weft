package daemonproto

import (
	"encoding/json"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

// LandReviewStop is supplied only by the coordinator from a confirmed terminal.
type LandReviewStop struct {
	Reason      string `json:"reason"`
	Gate        string `json:"requesting_gate,omitempty"`
	EventDigest string `json:"event_digest"`
}

// LandAcceptance identifies the provider judgment pinned to the original
// delivery. Waived must be present and empty in this protocol.
type LandAcceptance struct {
	ReviewRef  string         `json:"review_ref"`
	Operation  string         `json:"terminal_operation"`
	Reviewer   string         `json:"reviewer_id"`
	Kind       string         `json:"reviewer_kind"`
	ReviewedAt string         `json:"reviewed_at"`
	Stop       LandReviewStop `json:"stop"`
	Waived     []string       `json:"waived_gates"`
}

func validAcceptance(a *LandAcceptance, req LandAdmitRequest) bool {
	stop := req.RunEvidence.Stop
	if stop == nil {
		return a == nil
	}
	if a == nil || a.Stop != *stop || a.Kind != "human" || !gitLandText(a.Reviewer) ||
		a.Operation != req.RunEvidence.ReceiptRef || a.ReviewRef != req.ReviewRef ||
		a.Waived == nil || len(a.Waived) != 0 {
		return false
	}
	t, err := timefmt.Parse(a.ReviewedAt)
	return err == nil && !t.IsZero() && timefmt.Format(t) == a.ReviewedAt
}

const MethodLandAdmit = "landing.admit"

type LandRunEvidence struct {
	Stop       *LandReviewStop   `json:"review_stop,omitempty"`
	RunID      string            `json:"run_id"`
	Attempt    uint64            `json:"attempt"`
	ReceiptRef string            `json:"receipt_ref"`
	OwnerScope *AdhocEffectScope `json:"owner_scope,omitempty"`
	Actor      string            `json:"actor,omitempty"`
}

type LandAdmitRequest struct {
	Scope       GitLandScope    `json:"scope"`
	ItemKey     string          `json:"item_key"`
	Source      GitLandSource   `json:"source"`
	RunEvidence LandRunEvidence `json:"run_evidence"`
	OwnerInput  json.RawMessage `json:"owner_input,omitempty"`
	ReviewRef   string          `json:"review_ref"`
}

type LandAdmitDisposition string

const (
	LandAdmitted             LandAdmitDisposition = "admitted"
	LandMissingReviewVerdict LandAdmitDisposition = "missing-review-verdict"
	LandReviewNotApproved    LandAdmitDisposition = "review-not-approved"
)

type LandAdmitResponse struct {
	Acceptance        *LandAcceptance      `json:"acceptance,omitempty"`
	Scope             GitLandScope         `json:"scope"`
	ItemKey           string               `json:"item_key"`
	Source            GitLandSource        `json:"source"`
	Disposition       LandAdmitDisposition `json:"disposition"`
	AdmissionRef      string               `json:"admission_ref,omitempty"`
	EngineEvidenceRef string               `json:"engine_evidence_ref"`
	ReviewEvidenceRef string               `json:"review_evidence_ref,omitempty"`
	OwnerSubject      string               `json:"owner_subject,omitempty"`
	Detail            string               `json:"detail,omitempty"`
	NextStep          string               `json:"next_step,omitempty"`
}

func DecodeLandAdmitRequest(raw json.RawMessage) (LandAdmitRequest, error) {
	return decodeGitLand(raw, func(p LandAdmitRequest) bool {
		source := p.Source
		run := p.RunEvidence
		if stop := run.Stop; stop != nil && (run.OwnerScope == nil ||
			stop.Reason != executor.EscalationReasonHumanReviewRequest ||
			len(stop.EventDigest) != 64 || !gitLandOID.MatchString(stop.EventDigest) ||
			stop.Gate != "" && !gitLandText(stop.Gate)) {
			return false
		}
		return p.Scope.valid() && gitLandText(p.ItemKey) && gitLandText(p.ReviewRef) &&
			gitLandText(source.Repository) && gitLandRef(source.Ref) &&
			gitLandOID.MatchString(source.BaseOID) && gitLandOID.MatchString(source.HeadOID) &&
			gitLandText(run.RunID) && run.Attempt > 0 && gitLandText(run.ReceiptRef) &&
			validLandRunOwner(run, p.Scope.Project) && len(p.OwnerInput) <= 8192
	}, CodeInvalidParams)
}

func validLandRunOwner(run LandRunEvidence, project string) bool {
	scope := run.OwnerScope
	if scope == nil {
		return run.Actor == ""
	}
	return scope.SourceRoot == project && gitLandText(scope.Audience) &&
		gitLandText(scope.ProviderNamespace) && gitLandText(scope.ProviderPartition) &&
		gitLandText(scope.StoreID) && gitLandText(scope.TaskRef) &&
		gitLandText(scope.TaskLifetime) && gitLandText(scope.TaskGeneration) && gitLandText(run.Actor)
}

func DecodeLandAdmitResponse(raw json.RawMessage, req LandAdmitRequest) (LandAdmitResponse, error) {
	return decodeGitLand(raw, func(p LandAdmitResponse) bool {
		subject := ""
		if req.RunEvidence.OwnerScope != nil {
			subject = req.RunEvidence.OwnerScope.TaskRef
		}
		if p.Scope != req.Scope || p.ItemKey != req.ItemKey || p.Source != req.Source ||
			p.EngineEvidenceRef != req.RunEvidence.ReceiptRef || p.OwnerSubject != subject {
			return false
		}
		if p.Disposition != LandAdmitted && p.Acceptance != nil {
			return false
		}
		switch p.Disposition {
		case LandAdmitted:
			return validAcceptance(p.Acceptance, req) && gitLandText(p.AdmissionRef) && p.ReviewEvidenceRef == req.ReviewRef && p.Detail == "" && p.NextStep == ""
		case LandMissingReviewVerdict:
			return p.AdmissionRef == "" && p.ReviewEvidenceRef == "" && gitLandText(p.Detail) && gitLandText(p.NextStep)
		case LandReviewNotApproved:
			return p.AdmissionRef == "" && p.ReviewEvidenceRef == req.ReviewRef && gitLandText(p.Detail) && gitLandText(p.NextStep)
		default:
			return false
		}
	}, "INVALID_RESULT")
}
