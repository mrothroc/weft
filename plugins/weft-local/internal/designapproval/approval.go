// Package designapproval validates local design permission without performing
// lifecycle writes. Mechanical review, reviewer attestation, migration grants
// and operator override remain different sources of evidence.
package designapproval

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type Resolution struct {
	ApprovalSource    string                           `json:"approval_source"`
	ApprovalValid     bool                             `json:"approval_valid"`
	Rule              string                           `json:"rule,omitempty"`
	DesignRevision    model.DesignRevision             `json:"design_revision"`
	Attestation       *model.DesignAttestation         `json:"attestation"`
	LegacyGrandfather *model.DesignApprovalGrandfather `json:"legacy_grandfather"`
	OperatorOverride  *model.DesignOperatorOverride    `json:"operator_override"`
}

// ApprovalRevision identifies the artifact named by the returned evidence.
func (r Resolution) ApprovalRevision() *model.DesignRevision {
	switch {
	case r.Attestation != nil:
		return &r.Attestation.DesignRevision
	case r.LegacyGrandfather != nil:
		return &r.LegacyGrandfather.DesignRevision
	case r.OperatorOverride != nil:
		return &r.OperatorOverride.DesignRevision
	default:
		return nil
	}
}

// Refusal carries a stable rule for the plugin handler's existing error codes.
type Refusal struct {
	Rule    string
	Message string
	Cause   error
}

func (e *Refusal) Error() string { return e.Rule + ": " + e.Message }
func (e *Refusal) Unwrap() error { return e.Cause }

// RequireIndependence is shared by submissions and persisted-evidence checks.
// Identity kind never exempts a reviewer from either comparison.
func RequireIndependence(reviewer, author, claimant string) error {
	reviewer, author, claimant = strings.TrimSpace(reviewer), strings.TrimSpace(author), strings.TrimSpace(claimant)
	if author == "" {
		return &Refusal{Rule: "design_author_required", Message: "recorded design author is required", Cause: model.ErrInvalid}
	}
	if reviewer == "" {
		return &Refusal{Rule: "reviewer_id_required", Message: "reviewer of record is required", Cause: model.ErrInvalid}
	}
	if reviewer == author {
		return &Refusal{Rule: "reviewer_not_design_author", Message: fmt.Sprintf("reviewer %q matches recorded design author", reviewer), Cause: model.ErrForbidden}
	}
	if claimant != "" && reviewer == claimant {
		return &Refusal{Rule: "reviewer_not_task_claimant", Message: fmt.Sprintf("reviewer %q matches task claimant", reviewer), Cause: model.ErrForbidden}
	}
	return nil
}

func present(value any) bool {
	if value == nil {
		return false
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func:
		return !v.IsNil()
	default:
		return true
	}
}

// Ports declares every persistence dependency used to resolve design approval.
type Ports struct {
	Designs      storage.DesignStore
	Attestations storage.DesignAttestationReader
	Grandfathers storage.DesignApprovalGrandfatherReader
	Reviews      storage.ReviewResultStore
	Overrides    storage.DesignOperatorOverrideReader
}

// PortsFromStore adapts a full store at its wiring boundary. Optional readers
// remain nil when unavailable; ResolveCurrent refuses missing dependencies.
func PortsFromStore(store storage.Store) Ports {
	attestations, _ := store.(storage.DesignAttestationReader)
	grandfathers, _ := store.(storage.DesignApprovalGrandfatherReader)
	overrides, _ := store.(storage.DesignOperatorOverrideReader)
	return Ports{Designs: store, Reviews: store, Attestations: attestations, Grandfathers: grandfathers, Overrides: overrides}
}

// ResolveCurrent never computes migration enrollment from current task status.
// A latest attestation always takes precedence, including when it is invalid.
func ResolveCurrent(ctx context.Context, ports Ports, taskID string) (Resolution, error) {
	result := Resolution{ApprovalSource: "unknown", Rule: "approved_design_required"}
	designs := ports.Designs
	if !present(designs) {
		return result, fmt.Errorf("design store unavailable: %w", model.ErrServiceUnavailable)
	}
	design, err := designs.GetDesignByTaskID(ctx, taskID)
	if errors.Is(err, model.ErrNotFound) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if design == nil {
		return result, fmt.Errorf("design store returned no artifact without an error")
	}
	return ResolveDesign(ctx, ports, design)
}

// ResolveDesign evaluates the exact design being returned to the caller.
func ResolveDesign(ctx context.Context, ports Ports, design *model.Design) (Resolution, error) {
	result := Resolution{ApprovalSource: "unknown", Rule: "approved_design_required", DesignRevision: CurrentRevision(design)}
	if design.Status == string(model.DesignStatusApproved) && present(ports.Overrides) {
		override, err := ports.Overrides.GetDesignOperatorOverride(ctx, design.ID, result.DesignRevision.DesignUpdatedAt)
		switch {
		case errors.Is(err, model.ErrNotFound):
		case err != nil:
			return result, err
		default:
			result.ApprovalSource = model.DesignApprovalOperatorOverride
			result.Rule = "operator_override_evidence_invalid"
			if ValidOverride(design, override) {
				result.Rule = ""
				result.ApprovalValid = true
				result.OperatorOverride = override
			}
			return result, nil
		}
	}
	attestations := ports.Attestations
	if !present(attestations) {
		return result, fmt.Errorf("attestation reader unavailable: %w", model.ErrServiceUnavailable)
	}
	reviews := ports.Reviews
	if !present(reviews) {
		return result, fmt.Errorf("review evidence reader unavailable: %w", model.ErrServiceUnavailable)
	}
	grandfathers := ports.Grandfathers
	if !present(grandfathers) {
		return result, fmt.Errorf("grandfather approval reader unavailable: %w", model.ErrServiceUnavailable)
	}
	attestation, err := attestations.GetLatestDesignAttestation(ctx, design.ID)
	if err != nil && !errors.Is(err, model.ErrNotFound) {
		return result, err
	}
	if err == nil {
		if attestation == nil {
			return result, fmt.Errorf("attestation reader returned no evidence without an error")
		}
		result.ApprovalSource, result.Attestation = model.DesignApprovalAttestation, attestation
		result.Rule, err = validateAttestation(ctx, reviews, design, attestation)
		result.ApprovalValid = err == nil && result.Rule == ""
		return result, err
	}
	grandfather, err := grandfathers.GetDesignApprovalGrandfather(ctx, design.TaskID)
	if err != nil && !errors.Is(err, model.ErrNotFound) {
		return result, err
	}
	if err == nil {
		if grandfather == nil {
			return result, fmt.Errorf("grandfather reader returned no evidence without an error")
		}
		result.ApprovalSource, result.LegacyGrandfather = model.DesignApprovalGrandfathered, grandfather
		result.Rule, err = validateGrandfather(ctx, reviews, grandfathers, design, grandfather)
		result.ApprovalValid = err == nil && result.Rule == ""
		return result, err
	}
	// This lookup classifies unsupported evidence for an actionable refusal; it
	// cannot create permission or enroll a migration snapshot.
	rows, err := reviews.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: design.TaskID, ReviewType: model.ReviewTypeDesign})
	if err != nil {
		return result, err
	}
	if design.Status == string(model.DesignStatusApproved) {
		result.ApprovalSource = "legacy_or_manual"
	}
	for _, row := range rows {
		kind, err := evidenceKind(row.EvidenceJSON)
		if err != nil {
			return result, err
		}
		switch kind {
		case "design_operator_override":
			result.ApprovalSource, result.Rule = "operator_override", "operator_override_requires_audit_validation"
			return result, nil
		case "design_structural_review":
			if result.ApprovalSource == "unknown" {
				result.ApprovalSource = "structural"
			}
		case "":
			if row.Verdict == model.ReviewVerdictApproved && result.ApprovalSource == "unknown" {
				result.ApprovalSource = "legacy_or_manual"
			}
		}
	}
	return result, nil
}

func validateAttestation(ctx context.Context, reviews storage.ReviewResultStore, design *model.Design, a *model.DesignAttestation) (string, error) {
	if a.TaskID != design.TaskID || a.DesignID != design.ID || a.DesignAuthor != design.Author || (a.ReviewerKind != "agent" && a.ReviewerKind != "human") {
		return "attestation_evidence_invalid", nil
	}
	if err := RequireIndependence(a.ReviewerID, a.DesignAuthor, a.TaskClaimant); err != nil {
		var refusal *Refusal
		if errors.As(err, &refusal) {
			return refusal.Rule, nil
		}
		return "attestation_evidence_invalid", err
	}
	if a.Verdict != model.DesignAttestationApproved {
		return "design_needs_revision", nil
	}
	if design.Status != string(model.DesignStatusApproved) || a.DesignRevision.ContentSHA != pluginreview.DesignContentSHA(design.Content) || a.AppliedDesignUpdatedAt != timefmt.Format(design.UpdatedAt) {
		return "design_revision_mismatch", nil
	}
	review, err := reviews.GetReviewResult(ctx, a.StructuralReviewID)
	if err != nil {
		return "structural_receipt_invalid", err
	}
	if review == nil || review.TaskID != design.TaskID || review.ReviewType != model.ReviewTypeDesign || review.Verdict != model.ReviewVerdictStructuralPreconditionPassed {
		return "structural_precondition_required", nil
	}
	receipt, err := pluginreview.DecodeStructuralDesignReceipt(review.EvidenceJSON)
	if err != nil {
		return "structural_receipt_invalid", err
	}
	if receipt.DesignID != design.ID || receipt.ContentSHA != a.DesignRevision.ContentSHA || receipt.DesignUpdatedAt != a.DesignRevision.DesignUpdatedAt {
		return "design_revision_mismatch", nil
	}
	if err := receipt.RequirePass(); err != nil {
		return "structural_precondition_required", nil
	}
	return "", nil
}

func validateGrandfather(ctx context.Context, reviews storage.ReviewResultStore, reader storage.DesignApprovalGrandfatherReader, design *model.Design, g *model.DesignApprovalGrandfather) (string, error) {
	cutover, err := reader.GetDesignApprovalCutover(ctx)
	if err != nil {
		return "grandfather_evidence_invalid", err
	}
	if cutover == nil || cutover.Mode != "upgrade" || cutover.Kind != "design_attestation_cutover" || cutover.Version != 1 || cutover.SchemaVersion != 58 ||
		g.ApprovalSource != model.DesignApprovalGrandfathered || g.CutoverSchemaVersion != cutover.SchemaVersion || g.GrandfatheredAt != cutover.CreatedAt || g.TaskID != design.TaskID || g.DesignID != design.ID {
		return "grandfather_evidence_invalid", nil
	}
	if design.Status != string(model.DesignStatusApproved) || g.DesignAuthor != design.Author || g.DesignRevision.ContentSHA != pluginreview.DesignContentSHA(design.Content) || g.DesignRevision.DesignUpdatedAt != timefmt.Format(design.UpdatedAt) {
		return "design_revision_mismatch", nil
	}
	review, err := reviews.GetReviewResult(ctx, g.LegacyReviewID)
	if err != nil {
		return "grandfather_evidence_invalid", err
	}
	if review == nil || review.TaskID != design.TaskID || review.ReviewType != model.ReviewTypeDesign || review.Verdict != model.ReviewVerdictApproved {
		return "grandfather_evidence_invalid", nil
	}
	kind, err := evidenceKind(review.EvidenceJSON)
	if err != nil {
		return "grandfather_evidence_invalid", err
	}
	if kind != "" {
		return "grandfather_evidence_invalid", nil
	}
	return "", nil
}

func evidenceKind(evidence string) (string, error) {
	if strings.TrimSpace(evidence) == "" {
		return "", nil
	}
	return pluginreview.DecodeDesignEvidenceKind(evidence)
}
