package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// CodeAttestCommand is the typed attestation submission. Provider, file list
// and the stored trust label are deliberately absent: the service derives all
// three. There is no field through which a caller can name a trust label.
type CodeAttestCommand struct {
	ProjectID    string
	ReleaseID    string
	InputID      string
	ReviewerID   string
	ReviewerKind string
	Model        string
	Disposition  string
	Findings     []pluginreview.Finding
	Summary      string
	SubmittedBy  string
	Policy       reviewchain.Policy
}

// CodeAttestationRefusal is the typed refusal for an attestation submission.
// Rule names the missing or mismatched fact so a caller can correct it.
type CodeAttestationRefusal struct {
	Rule    string
	Message string
	Cause   error
}

func (e *CodeAttestationRefusal) Error() string { return e.Rule + ": " + e.Message }
func (e *CodeAttestationRefusal) Unwrap() error { return e.Cause }

// CodeAttestationResult is the finalized V2 row and its decoded evidence.
type CodeAttestationResult struct {
	Result     *model.ReviewResult    `json:"result"`
	Evidence   releasecode.EvidenceV2 `json:"evidence"`
	Idempotent bool                   `json:"idempotent"`
}

// ReleaseCodeAttestService records one independent human or agent verdict
// against a pending attestation attempt. It never accepts a caller-supplied
// provider, file list or trust label.
type ReleaseCodeAttestService struct{ store storage.Store }

func NewReleaseCodeAttestService(store storage.Store) *ReleaseCodeAttestService {
	return &ReleaseCodeAttestService{store: store}
}

func codeAttestRefusal(rule, message string, cause error) error {
	return &CodeAttestationRefusal{Rule: rule, Message: message, Cause: cause}
}

// Attest validates a submission against the release's pending attestation
// attempt and finalizes it once with a V2 evidence row. A repeated identical
// submission reads the existing row; a conflicting one refuses.
func (s *ReleaseCodeAttestService) Attest(ctx context.Context, cmd CodeAttestCommand) (*CodeAttestationResult, error) {
	if s == nil || s.store == nil {
		return nil, codeAttestRefusal("attest_storage_required", "release review storage is required", model.ErrServiceUnavailable)
	}
	projectID := strings.TrimSpace(cmd.ProjectID)
	releaseID := strings.TrimSpace(cmd.ReleaseID)
	inputID := strings.TrimSpace(cmd.InputID)
	reviewerID := strings.TrimSpace(cmd.ReviewerID)
	reviewerKind := strings.TrimSpace(cmd.ReviewerKind)
	modelID := strings.TrimSpace(cmd.Model)
	disposition := strings.ToLower(strings.TrimSpace(cmd.Disposition))
	summary := strings.TrimSpace(cmd.Summary)
	submittedBy := strings.TrimSpace(cmd.SubmittedBy)

	if projectID == "" || releaseID == "" {
		return nil, codeAttestRefusal("scope_required", "project_id and release_id are both required", model.ErrInvalid)
	}
	if inputID == "" {
		return nil, codeAttestRefusal("input_id_required", "input_id is required", model.ErrInvalid)
	}
	if reviewerID == "" {
		return nil, codeAttestRefusal("reviewer_id_required", "reviewer_id is required", model.ErrInvalid)
	}
	if reviewerKind != "agent" && reviewerKind != "human" {
		return nil, codeAttestRefusal("reviewer_kind_invalid", "reviewer_kind must be agent or human", model.ErrInvalid)
	}
	switch disposition {
	case releasecode.DispositionApproved, releasecode.DispositionNeedsRevision, releasecode.DispositionRejected:
	default:
		return nil, codeAttestRefusal("disposition_invalid", "disposition must be approved, needs_revision or rejected", model.ErrInvalid)
	}
	if summary == "" {
		return nil, codeAttestRefusal("summary_required", "summary is required", model.ErrInvalid)
	}
	if disposition == releasecode.DispositionNeedsRevision && len(cmd.Findings) == 0 {
		return nil, codeAttestRefusal("findings_required", "needs_revision requires at least one finding", model.ErrInvalid)
	}

	attestSpec, ok := codeAttestSpec(cmd.Policy)
	if !ok {
		return nil, codeAttestRefusal("attest_slot_missing", "the review policy declares no attest reviewer", model.ErrInvalid)
	}
	port, ok := s.store.(storage.ReleaseReviewStore)
	if !ok {
		return nil, codeAttestRefusal("attest_storage_required", "release review attempt storage is unavailable", model.ErrServiceUnavailable)
	}
	project, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return nil, fmt.Errorf("project reader returned nil without an error")
	}
	release, err := s.store.GetRelease(ctx, releaseID)
	if err != nil {
		return nil, err
	}
	if release == nil || release.ProjectID != project.ID {
		return nil, codeAttestRefusal("scope_mismatch", "release does not belong to project", model.ErrInvalid)
	}

	active, err := codeAttestActiveProvider(ctx)
	if err != nil {
		return nil, codeAttestRefusal("review_owner_unavailable", err.Error(), model.ErrServiceUnavailable)
	}

	latest, err := port.LatestReleaseReviewAttempt(ctx, releaseID, attestSpec.ID)
	if err != nil {
		return nil, err
	}
	if latest == nil {
		return nil, codeAttestRefusal("no_pending_attestation", "no attestation attempt is pending for this release", model.ErrNotFound)
	}
	if latest.ProjectID != projectID || latest.ReleaseID != releaseID || latest.Slot != attestSpec.ID {
		return nil, codeAttestRefusal("scope_mismatch", "pending attempt belongs to another scope or slot", model.ErrInvalid)
	}
	// The attempt's stored request is the reviewed scope. A pre-v84 attempt has
	// none, so its scope is unknown and must never be guessed. The committed
	// digest, the submitted input id and the stored bytes must all agree before
	// the request is trusted for the prior-slot comparison.
	if len(latest.RequestJSON) == 0 {
		return nil, codeAttestRefusal("pending_scope_unknown", "the pending attestation has no stored request; its scope cannot be established", model.ErrConflict)
	}
	if latest.InputDigest != inputID {
		return nil, codeAttestRefusal("input_id_mismatch", fmt.Sprintf("pending attestation is bound to input %q, not %q", latest.InputDigest, inputID), model.ErrConflict)
	}
	sum := sha256.Sum256(latest.RequestJSON)
	if hex.EncodeToString(sum[:]) != inputID {
		return nil, codeAttestRefusal("stored_request_digest_mismatch", "the pending attestation's stored request does not hash to the submitted input id", model.ErrConflict)
	}
	pending, err := codeAttestDecodeRequest(latest.RequestJSON, inputID)
	if err != nil {
		return nil, codeAttestRefusal("pending_request_invalid", err.Error(), model.ErrInvalid)
	}

	evidence := codeAttestEvidence(attestSpec, latest, cmd, findingsAsEvidence(cmd.Findings), submittedBy, summary, disposition)
	evidence.Normalize()
	if err := evidence.Validate(projectID, releaseID, disposition); err != nil {
		return nil, codeAttestRefusal("invalid_submission", err.Error(), model.ErrInvalid)
	}
	findingsJSON, err := json.Marshal(evidence.Findings)
	if err != nil {
		return nil, err
	}
	evidenceJSON, err := json.Marshal(evidence)
	if err != nil {
		return nil, err
	}

	if latest.State != model.ReleaseReviewAttemptBound {
		if latest.State == model.ReleaseReviewAttemptFinalized {
			same, err := codeAttestSameSubmission(ctx, s.store, latest.ResultID, evidence)
			if err != nil {
				return nil, err
			}
			if same {
				existing, err := s.store.GetReviewResult(ctx, latest.ResultID)
				if err != nil {
					return nil, err
				}
				return &CodeAttestationResult{Result: existing, Evidence: evidence, Idempotent: true}, nil
			}
			return nil, codeAttestRefusal("already_finalized", "the attestation slot is already finalized and this submission differs", model.ErrConflict)
		}
		return nil, codeAttestRefusal("no_pending_attestation", fmt.Sprintf("attestation attempt is %q, not bound", latest.State), model.ErrConflict)
	}

	// The recorded owner must still be the active review:code provider.
	if latest.OwnerPluginID != active.PluginID || latest.OwnerSource != active.DiscoverySource || latest.OwnerComponent != active.Component {
		return nil, codeAttestRefusal("owner_not_active", fmt.Sprintf("attestation attempt owner %s/%s/%s is not the active review:code provider %s/%s/%s", latest.OwnerPluginID, latest.OwnerSource, latest.OwnerComponent, active.PluginID, active.DiscoverySource, active.Component), model.ErrConflict)
	}
	// Independence: the reviewer must not be any claimant of any release task.
	tasks, err := s.store.ListTasks(ctx, storage.TaskFilter{ReleaseID: releaseID})
	if err != nil {
		return nil, err
	}
	for _, task := range tasks {
		if strings.EqualFold(strings.TrimSpace(task.ClaimedBy), reviewerID) {
			return nil, codeAttestRefusal("reviewer_is_claimant", fmt.Sprintf("reviewer %q claimed release task %s", reviewerID, task.ID), model.ErrForbidden)
		}
	}
	if modelID != "" && slices.Contains(cmd.Policy.ImplementerModels, modelID) {
		return nil, codeAttestRefusal("implementer_model", fmt.Sprintf("reviewer model %q is a declared implementer model", modelID), model.ErrForbidden)
	}
	if err := s.requirePriorSteps(ctx, cmd.Policy, attestSpec, pending, port); err != nil {
		return nil, err
	}

	row, err := port.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{
		AttemptID:    latest.AttemptID,
		Verdict:      disposition,
		FindingsJSON: string(findingsJSON),
		EvidenceJSON: string(evidenceJSON),
	})
	if err != nil {
		// A racing finalize may have won; re-read and classify the tie.
		winner, readErr := port.LatestReleaseReviewAttempt(ctx, releaseID, attestSpec.ID)
		if readErr == nil && winner != nil && winner.State == model.ReleaseReviewAttemptFinalized && winner.ResultID != "" {
			same, sameErr := codeAttestSameSubmission(ctx, s.store, winner.ResultID, evidence)
			if sameErr == nil && same {
				existing, getErr := s.store.GetReviewResult(ctx, winner.ResultID)
				if getErr != nil {
					return nil, getErr
				}
				return &CodeAttestationResult{Result: existing, Evidence: evidence, Idempotent: true}, nil
			}
			return nil, codeAttestRefusal("already_finalized", "the attestation slot is already finalized and this submission differs", model.ErrConflict)
		}
		return nil, err
	}
	stored, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		return nil, err
	}
	return &CodeAttestationResult{Result: row, Evidence: stored}, nil
}

func codeAttestActiveProvider(ctx context.Context) (transport.CapabilityProvider, error) {
	if _, err := releasecode.ReviewRecipient(ctx); err != nil {
		return transport.CapabilityProvider{}, err
	}
	snapshot, err := transport.RuntimeContextFromContext(ctx)
	if err != nil {
		return transport.CapabilityProvider{}, err
	}
	providers := snapshot.Capabilities["review:code"]
	if len(providers) != 1 {
		return transport.CapabilityProvider{}, errors.New("host runtime context must identify exactly one active review:code provider")
	}
	return providers[0], nil
}

func codeAttestSpec(policy reviewchain.Policy) (reviewchain.ReviewerSpec, bool) {
	for _, spec := range policy.Reviewers {
		if spec.Kind == reviewchain.KindAttest {
			return spec, true
		}
	}
	return reviewchain.ReviewerSpec{}, false
}

// requirePriorSteps requires every reviewer that precedes the attest slot in
// policy order to have a completed, non-refusing row for the same reviewed
// scope. Each prior attempt's stored request is compared field by field against
// the pending request; the reviewer identity fields are expected to differ
// between slots and are deliberately not compared.
func (s *ReleaseCodeAttestService) requirePriorSteps(ctx context.Context, policy reviewchain.Policy, attest reviewchain.ReviewerSpec, pending reviewer.Request, port storage.ReleaseReviewStore) error {
	for _, spec := range policy.Reviewers {
		if spec.ID == attest.ID {
			return nil
		}
		prior, err := port.LatestReleaseReviewAttempt(ctx, pending.ReleaseID, spec.ID)
		if err != nil {
			return err
		}
		if prior == nil || prior.State != model.ReleaseReviewAttemptFinalized || prior.ResultID == "" {
			return codeAttestRefusal("prior_step_required", fmt.Sprintf("earlier reviewer %q has no completed row", spec.ID), model.ErrConflict)
		}
		if len(prior.RequestJSON) == 0 {
			return codeAttestRefusal("prior_scope_unknown", fmt.Sprintf("earlier reviewer %q has no stored request; its scope cannot be established", spec.ID), model.ErrConflict)
		}
		priorRequest, err := codeAttestDecodeRequest(prior.RequestJSON, prior.RequestSHA256)
		if err != nil {
			return codeAttestRefusal("prior_request_invalid", fmt.Sprintf("earlier reviewer %q: %v", spec.ID, err), model.ErrInvalid)
		}
		row, err := s.store.GetReviewResult(ctx, prior.ResultID)
		if err != nil {
			return err
		}
		switch row.Verdict {
		case releasecode.DispositionStructural, releasecode.DispositionApproved:
		default:
			return codeAttestRefusal("prior_step_refused", fmt.Sprintf("earlier reviewer %q did not pass (%s)", spec.ID, row.Verdict), model.ErrConflict)
		}
		if !codeAttestScopeMatches(pending, priorRequest) {
			return codeAttestRefusal("prior_step_scope_mismatch", fmt.Sprintf("earlier reviewer %q completed under another scope", spec.ID), model.ErrConflict)
		}
	}
	return codeAttestRefusal("attest_slot_missing", "the review policy declares no attest reviewer", model.ErrInvalid)
}

// codeAttestDecodeRequest decodes an attempt's stored canonical request. The
// stored bytes are the reviewer package's digest input, so they omit input_id;
// the committed digest is restored before the package decoder validates the
// request. The reviewer package stays the single V1 request codec.
func codeAttestDecodeRequest(requestJSON []byte, digest string) (reviewer.Request, error) {
	var request reviewer.Request
	if err := json.Unmarshal(requestJSON, &request); err != nil {
		return reviewer.Request{}, fmt.Errorf("stored review request is not valid JSON: %w", err)
	}
	request.InputID = digest
	wire, err := json.Marshal(request)
	if err != nil {
		return reviewer.Request{}, fmt.Errorf("re-encoding stored review request: %w", err)
	}
	return reviewer.DecodeRequest(wire)
}

// codeAttestScopeMatches reports whether two reviewer requests describe the
// same reviewed scope. The reviewer identity (id, trust kind, provider tuple,
// adapter provenance and model) legitimately differs between slots and is not
// compared. Base ref, head commit, roster, guidance, policy digest, project and
// release must all agree.
func codeAttestScopeMatches(pending, prior reviewer.Request) bool {
	return pending.ProjectID == prior.ProjectID &&
		pending.ReleaseID == prior.ReleaseID &&
		pending.BaseRef == prior.BaseRef &&
		pending.HeadCommit == prior.HeadCommit &&
		pending.Guidance == prior.Guidance &&
		pending.PolicySHA256 == prior.PolicySHA256 &&
		slices.Equal(pending.Roster.TaskIDs, prior.Roster.TaskIDs) &&
		slices.Equal(pending.Roster.Files, prior.Roster.Files)
}

func codeAttestEvidence(spec reviewchain.ReviewerSpec, attempt *model.ReleaseReviewAttempt, cmd CodeAttestCommand, findings []releasecode.EvidenceFinding, submittedBy, summary, disposition string) releasecode.EvidenceV2 {
	owner := releasecode.Tuple{PluginID: attempt.OwnerPluginID, DiscoverySource: attempt.OwnerSource, Component: attempt.OwnerComponent}
	return releasecode.EvidenceV2{
		Version:       releasecode.Version2,
		AttemptID:     attempt.AttemptID,
		Slot:          spec.ID,
		ProjectID:     attempt.ProjectID,
		ReleaseID:     attempt.ReleaseID,
		RequestSHA256: attempt.InputDigest,
		PolicySHA256:  attempt.PolicySHA256,
		Owner:         owner,
		Provider:      owner,
		Adapter:       releasecode.Adapter{Version: attempt.AdapterVersion, ConfigSHA256: attempt.ConfigSHA256},
		SubmittedBy:   submittedBy,
		ReviewerID:    strings.TrimSpace(cmd.ReviewerID),
		ReviewerKind:  strings.TrimSpace(cmd.ReviewerKind),
		Model:         strings.TrimSpace(cmd.Model),
		TrustKind:     "human",
		Summary:       summary,
		Disposition:   disposition,
		Complete:      true,
		Findings:      findings,
	}
}

// findingsAsEvidence normalizes ordered V1 findings to stored evidence
// findings. An absent category is stored as uncategorized, never eligible.
func findingsAsEvidence(findings []pluginreview.Finding) []releasecode.EvidenceFinding {
	out := make([]releasecode.EvidenceFinding, 0, len(findings))
	for _, f := range findings {
		category := strings.TrimSpace(f.Category)
		if category == "" {
			category = releasecode.UncategorizedCategory
		}
		out = append(out, releasecode.EvidenceFinding{
			Severity:       pluginreview.NormalizeSeverity(f.Severity),
			File:           strings.TrimSpace(f.File),
			Message:        strings.TrimSpace(f.Message),
			Category:       category,
			Recommendation: f.RecommendationText(),
			Line:           f.Line,
		})
	}
	return out
}

// codeAttestSameSubmission compares a candidate submission against the stored
// evidence so an identical retry reads the row and a changed one refuses.
func codeAttestSameSubmission(ctx context.Context, store storage.Store, resultID string, candidate releasecode.EvidenceV2) (bool, error) {
	row, err := store.GetReviewResult(ctx, resultID)
	if err != nil {
		return false, err
	}
	stored, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		return false, err
	}
	if stored.AttemptID != candidate.AttemptID || stored.Slot != candidate.Slot || stored.RequestSHA256 != candidate.RequestSHA256 {
		return false, nil
	}
	if stored.ReviewerID != candidate.ReviewerID || stored.ReviewerKind != candidate.ReviewerKind || stored.Model != candidate.Model {
		return false, nil
	}
	if stored.TrustKind != candidate.TrustKind || stored.Disposition != candidate.Disposition || stored.Summary != candidate.Summary || stored.SubmittedBy != candidate.SubmittedBy {
		return false, nil
	}
	return slices.Equal(stored.Findings, candidate.Findings), nil
}
