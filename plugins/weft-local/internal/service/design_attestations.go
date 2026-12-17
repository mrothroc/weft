package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/designtransition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// DesignAttestationCommand pins the artifact a reviewer actually judged.
// Findings are normalized before persistence and exact retry comparison.
type DesignAttestationCommand struct {
	TaskID             string
	StructuralReviewID string
	ReviewerID         string
	ReviewerKind       string
	Verdict            string
	Findings           []pluginreview.Finding
}

type DesignAttestationResult struct {
	Attestation    *model.DesignAttestation `json:"attestation"`
	Design         *model.Design            `json:"design"`
	Task           *model.Task              `json:"task"`
	Idempotent     bool                     `json:"idempotent"`
	ApprovalSource string                   `json:"approval_source"`
}

// DesignAttestationService never falls back to separate remote writes.
type DesignAttestationService struct {
	store storage.DesignAttestationTransactionStore
	tasks *TaskService
}

func NewDesignAttestationService(store storage.DesignAttestationTransactionStore, tasks *TaskService) *DesignAttestationService {
	return &DesignAttestationService{store: store, tasks: tasks}
}

func attestationRefusal(rule, message string, cause error) error {
	return &designapproval.Refusal{Rule: rule, Message: message, Cause: cause}
}

// Keep the public findings rule while distinguishing a correctable verdict.
var errInvalidFindingSeverity = fmt.Errorf("unknown finding severity: %w", model.ErrInvalid)

func normalizeAttestationCommand(c DesignAttestationCommand) (DesignAttestationCommand, error) {
	c.TaskID = strings.TrimSpace(c.TaskID)
	c.StructuralReviewID = strings.TrimSpace(c.StructuralReviewID)
	c.ReviewerID = strings.TrimSpace(c.ReviewerID)
	c.ReviewerKind = strings.TrimSpace(c.ReviewerKind)
	c.Verdict = strings.TrimSpace(c.Verdict)
	for _, field := range []struct{ name, value string }{{"task_id", c.TaskID}, {"structural_review_id", c.StructuralReviewID}, {"reviewer_id", c.ReviewerID}} {
		if field.value == "" {
			return c, attestationRefusal(field.name+"_required", field.name+" is required", model.ErrInvalid)
		}
	}
	if c.ReviewerKind != "agent" && c.ReviewerKind != "human" {
		return c, attestationRefusal("reviewer_kind_invalid", "reviewer_kind must be agent or human", model.ErrInvalid)
	}
	if c.Verdict != model.DesignAttestationApproved && c.Verdict != model.DesignAttestationNeedsRevision {
		return c, attestationRefusal("verdict_invalid", "verdict must be APPROVED or NEEDS_REVISION", model.ErrInvalid)
	}
	c.Findings = append([]pluginreview.Finding{}, c.Findings...)
	if c.Verdict == model.DesignAttestationNeedsRevision && len(c.Findings) == 0 {
		return c, attestationRefusal("findings_required", "NEEDS_REVISION requires findings", model.ErrInvalid)
	}
	for i := range c.Findings {
		f := &c.Findings[i]
		f.Message = strings.TrimSpace(f.Message)
		f.Severity = attestationSeverity(f.Severity)
		if f.Recommendation == nil {
			f.Recommendation = new("")
		}
		f.TaskID = strings.TrimSpace(f.TaskID)
		f.Source = strings.TrimSpace(f.Source)
		f.ActionClass = strings.TrimSpace(f.ActionClass)
		if f.Severity == "" {
			f.Severity = "INFO"
			if c.Verdict == model.DesignAttestationNeedsRevision {
				f.Severity = "MEDIUM"
			}
		}
		_, validSeverity := pluginreview.SeverityCostOf(f.Severity)
		if f.Message == "" || f.Line < 0 || (f.TaskID != "" && f.TaskID != c.TaskID) || (f.Source != "" && f.Source != "artifact" && f.Source != "context") || (f.ActionClass != "" && f.ActionClass != "AUTO_FIX" && f.ActionClass != "HUMAN_DECISION") {
			return c, attestationRefusal("findings_invalid", fmt.Sprintf("finding %d violates the findings contract", i), model.ErrInvalid)
		}
		if !validSeverity {
			return c, attestationRefusal("findings_invalid", fmt.Sprintf("finding %d has invalid severity. Use one of %s for severity.", i, strings.Join(pluginreview.OrderedSeverities, ", ")), errInvalidFindingSeverity)
		}
	}
	return c, nil
}

func attestationSeverity(severity string) string {
	normalized := pluginreview.NormalizeSeverity(severity)
	if normalized == "SUGGESTION" {
		return "LOW"
	}
	return normalized
}

func sameAttestationRequest(a *model.DesignAttestation, c DesignAttestationCommand) bool {
	return a.StructuralReviewID == c.StructuralReviewID && a.ReviewerID == c.ReviewerID && a.ReviewerKind == c.ReviewerKind && a.Verdict == c.Verdict &&
		slices.EqualFunc(a.Findings, c.Findings, func(saved, submitted pluginreview.Finding) bool {
			if saved.RecommendationText() != submitted.RecommendationText() {
				return false
			}
			saved.Severity = attestationSeverity(saved.Severity)
			saved.Recommendation = submitted.Recommendation
			return saved == submitted
		})
}

func attestationForResponse(attestation *model.DesignAttestation) *model.DesignAttestation {
	out := *attestation
	out.Findings = slices.Clone(out.Findings)
	for i := range out.Findings {
		out.Findings[i].Severity = attestationSeverity(out.Findings[i].Severity)
		if out.Findings[i].Recommendation == nil {
			out.Findings[i].Recommendation = new("")
		}
	}
	return &out
}

// Attest commits design, evidence, task and mandatory history together. The
// caller's configured process policy remains authoritative for every edge.
func (s *DesignAttestationService) Attest(ctx context.Context, command DesignAttestationCommand) (*DesignAttestationResult, error) {
	if s == nil || s.store == nil || (reflect.ValueOf(s.store).Kind() == reflect.Pointer && reflect.ValueOf(s.store).IsNil()) || s.tasks == nil {
		return nil, attestationRefusal("attestation_storage_required", "real local transaction and task service required", model.ErrServiceUnavailable)
	}
	c, err := normalizeAttestationCommand(command)
	if err != nil {
		return nil, err
	}
	var result *DesignAttestationResult
	err = s.store.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
		result, err = s.attestInTransaction(ctx, tx, c, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("attestation transaction returned no result")
	}
	return result, nil
}

// attestInTransaction shares canonical policy; only a fenced proof admits a lock.
func (s *DesignAttestationService) attestInTransaction(ctx context.Context, tx storage.Store, c DesignAttestationCommand, proof *inRunAttestationProof) (*DesignAttestationResult, error) {
	var result *DesignAttestationResult
	err := func() error {
		reader, ok := tx.(storage.DesignAttestationReader)
		if !ok {
			return attestationRefusal("attestation_storage_required", "transaction evidence reader required", model.ErrServiceUnavailable)
		}
		writer, ok := tx.(storage.DesignAttestationWriter)
		if !ok {
			return attestationRefusal("attestation_storage_required", "transaction evidence writer required", model.ErrServiceUnavailable)
		}
		contextReader, ok := tx.(storage.DesignAttestationContextReader)
		if !ok {
			return attestationRefusal("attestation_storage_required", "transaction review context required", model.ErrServiceUnavailable)
		}
		task, err := tx.GetTask(ctx, c.TaskID)
		if err != nil {
			return err
		}
		design, err := tx.GetDesignByTaskID(ctx, c.TaskID)
		if err != nil {
			return err
		}
		if task == nil || design == nil {
			return fmt.Errorf("artifact reader returned nil without an error")
		}
		if err := designapproval.RequireIndependence(c.ReviewerID, design.Author, task.ClaimedBy); err != nil {
			return err
		}
		stateError := func() error {
			return attestationRefusal("attestation_source_state", fmt.Sprintf("task state %q, design state %q, lock %q cannot attest; return to the design phase", task.Status, design.Status, task.LockedBy), model.ErrInvalid)
		}
		if task.Status == model.TaskStatusCancelled || (task.LockedBy != "" && (proof == nil || proof.parent != task.LockedBy || proof.parent != task.ClaimedBy || proof.actor != c.ReviewerID || proof.task != task.ID)) {
			return stateError()
		}
		latest, err := reader.GetLatestDesignAttestation(ctx, design.ID)
		if err != nil && !errors.Is(err, model.ErrNotFound) {
			return err
		}
		if err == nil && latest == nil {
			return fmt.Errorf("attestation reader returned nil evidence")
		}
		hash := pluginreview.DesignContentSHA(design.Content)
		stamp := timefmt.Format(design.UpdatedAt)
		if latest != nil && latest.Verdict == model.DesignAttestationApproved && latest.DesignRevision.ContentSHA == hash && latest.AppliedDesignUpdatedAt == stamp {
			if !sameAttestationRequest(latest, c) {
				return attestationRefusal("approved_revision_immutable", "approved revision permits only an exact retry", model.ErrConflict)
			}
			resolved, err := designapproval.ResolveCurrent(ctx, designapproval.PortsFromStore(tx), c.TaskID)
			if err != nil {
				return err
			}
			if !resolved.ApprovalValid {
				return attestationRefusal(resolved.Rule, "approved revision evidence no longer validates", model.ErrConflict)
			}
			result = &DesignAttestationResult{Attestation: attestationForResponse(latest), Design: design, Task: task, Idempotent: true, ApprovalSource: model.DesignApprovalAttestation}
			return nil
		}
		if design.Status != string(model.DesignStatusDraft) {
			return stateError()
		}
		switch task.Status {
		case model.TaskStatusNeedsDesign, model.TaskStatusDesignReady:
		case model.TaskStatusClaimed:
			cycle, err := contextReader.GetDesignCycleState(ctx, task.ID)
			if err != nil {
				return err
			}
			if cycle == nil || !cycle.HasDesignOrigin || cycle.ImplementationStarted {
				return stateError()
			}
		default:
			return stateError()
		}
		review, err := tx.GetReviewResult(ctx, c.StructuralReviewID)
		if err != nil {
			return err
		}
		if review == nil {
			return fmt.Errorf("structural review reader returned nil evidence")
		}
		receipt, err := pluginreview.DecodeStructuralDesignReceipt(review.EvidenceJSON)
		if err != nil {
			return attestationRefusal("structural_receipt_invalid", "stored structural receipt cannot be decoded", err)
		}
		if review.TaskID != task.ID || review.ReviewType != model.ReviewTypeDesign || receipt.DesignID != design.ID {
			return attestationRefusal("structural_receipt_invalid", "receipt belongs to another artifact", model.ErrInvalid)
		}
		revision := model.DesignRevision{ContentSHA: hash, DesignUpdatedAt: stamp}
		if receipt.ContentSHA != hash || receipt.DesignUpdatedAt != stamp {
			return attestationRefusal("design_revision_mismatch", "receipt is stale; run structural review on the current design", model.ErrConflict)
		}
		newest, err := contextReader.GetLatestStructuralDesignReview(ctx, design.ID, revision)
		var invalidEvidence *pluginreview.DesignEvidenceError
		if errors.As(err, &invalidEvidence) {
			return attestationRefusal("structural_receipt_invalid", "stored structural receipt cannot be decoded", err)
		}
		if errors.Is(err, model.ErrNotFound) {
			return attestationRefusal("structural_precondition_required", "current structural receipt required", model.ErrInvalid)
		}
		if err != nil {
			return err
		}
		if newest == nil || newest.ID != review.ID || review.Verdict != model.ReviewVerdictStructuralPreconditionPassed {
			return attestationRefusal("structural_precondition_required", "latest structural attempt must pass and be the named receipt", model.ErrInvalid)
		}
		if err := receipt.RequirePass(); err != nil {
			return attestationRefusal("structural_precondition_required", "structural precondition did not pass", model.ErrInvalid)
		}
		if c.Verdict == model.DesignAttestationApproved && !slices.ContainsFunc(receipt.CheckResults, func(check pluginreview.StructuralCheck) bool {
			return check.Name == pluginreview.KBConstraintCheckName && check.Completed
		}) {
			return attestationRefusal("structural_precondition_required", "run designs review again to check project decisions before approval", model.ErrInvalid)
		}
		if latest != nil && latest.DesignRevision == revision && sameAttestationRequest(latest, c) {
			result = &DesignAttestationResult{Attestation: attestationForResponse(latest), Design: design, Task: task, Idempotent: true, ApprovalSource: model.DesignApprovalAttestation}
			return nil
		}
		bound := s.tasks.InTransaction(tx)
		// Validate transaction rebinding before speculative writes, including when
		// negative feedback leaves an already-needs_design task status unchanged.
		bound, err = bound.requiredAuditTransaction()
		if err != nil {
			return err
		}
		id, err := model.GenerateID()
		if err != nil {
			return err
		}
		if c.Verdict == model.DesignAttestationApproved {
			_, sm, err := designtransition.Lifecycle()
			if err != nil {
				return err
			}
			if !sm.IsLegalTransition(design.Status, string(model.DesignStatusApproved)) {
				return stateError()
			}
			statusWriter, ok := tx.(storage.DesignApprovalStatusWriter)
			if !ok {
				return attestationRefusal("attestation_storage_required", "transactional design approval writer required", model.ErrServiceUnavailable)
			}
			now := time.Now()
			design, err = statusWriter.ApplyDesignApproval(ctx, design.ID, design.UpdatedAt, &now)
			if err != nil {
				return err
			}
		}
		attestation, err := writer.CreateDesignAttestation(ctx, model.DesignAttestation{ID: id, TaskID: task.ID, DesignID: design.ID, StructuralReviewID: review.ID, ReviewerID: c.ReviewerID, ReviewerKind: c.ReviewerKind, Verdict: c.Verdict, Findings: c.Findings, DesignRevision: revision, AppliedDesignUpdatedAt: timefmt.Format(design.UpdatedAt), DesignAuthor: design.Author, TaskClaimant: task.ClaimedBy})
		if err != nil {
			return err
		}
		path := []model.TaskStatus{}
		if c.Verdict == model.DesignAttestationApproved {
			path = designReadinessPath(task.Status)
		} else if task.Status != model.TaskStatusNeedsDesign {
			path = append(path, model.TaskStatusNeedsDesign)
		}
		reason := fmt.Sprintf("design attestation %s; structural review %s; verdict %s", attestation.ID, review.ID, c.Verdict)
		for _, target := range path {
			task, err = bound.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: target, ExpectedUpdatedAt: &task.UpdatedAt, ChangedBy: c.ReviewerID, Reason: reason, RequireAudit: true})
			if err != nil {
				return err
			}
		}
		result = &DesignAttestationResult{Attestation: attestation, Design: design, Task: task, ApprovalSource: model.DesignApprovalAttestation}
		return nil
	}()
	return result, err
}

func designReadinessPath(source model.TaskStatus) []model.TaskStatus {
	switch source {
	case model.TaskStatusClaimed:
		return []model.TaskStatus{model.TaskStatusNeedsDesign, model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation}
	case model.TaskStatusDesignReady:
		return []model.TaskStatus{model.TaskStatusReadyForImplementation}
	default:
		return []model.TaskStatus{model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation}
	}
}
