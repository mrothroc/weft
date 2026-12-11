package daemonproto

import "encoding/json"

const MethodLandAdmit = "landing.admit"

type LandRunEvidence struct {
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
		switch p.Disposition {
		case LandAdmitted:
			return gitLandText(p.AdmissionRef) && p.ReviewEvidenceRef == req.ReviewRef && p.Detail == "" && p.NextStep == ""
		case LandMissingReviewVerdict:
			return p.AdmissionRef == "" && p.ReviewEvidenceRef == "" && gitLandText(p.Detail) && gitLandText(p.NextStep)
		case LandReviewNotApproved:
			return p.AdmissionRef == "" && p.ReviewEvidenceRef == req.ReviewRef && gitLandText(p.Detail) && gitLandText(p.NextStep)
		default:
			return false
		}
	}, "INVALID_RESULT")
}
