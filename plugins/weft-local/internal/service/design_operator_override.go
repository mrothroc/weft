package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/operator"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type DesignOperatorOverrideResult struct {
	Design   *model.Design
	Approval designapproval.Resolution
}

// ApproveByOperator shares the local attestation transaction owner. The
// process principal is sampled here, independently of the name in the request.
func (s *DesignAttestationService) ApproveByOperator(ctx context.Context, designID, approver, reason string) (*DesignOperatorOverrideResult, error) {
	approver, reason = strings.TrimSpace(approver), strings.TrimSpace(reason)
	if !designapproval.NamedApprover(approver) || reason == "" {
		return nil, fmt.Errorf("approval requires a named --approver and a nonblank --override-reason. %s: %w",
			designapproval.Guidance("<task-id>", designID), model.ErrInvalid)
	}
	principal, ok := operator.Principal(os.Geteuid())
	if !ok {
		return nil, fmt.Errorf("design override requires the local operator and refuses worker credentials: %w", model.ErrForbidden)
	}
	if s.store == nil || s.tasks == nil {
		return nil, fmt.Errorf("design override requires local transactional storage: %w", model.ErrServiceUnavailable)
	}
	var result *DesignOperatorOverrideResult
	err := s.store.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
		var err error
		result, err = s.applyOperatorOverride(ctx, tx, designID, approver, reason, principal)
		return err
	})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("design override transaction returned no result: %w", model.ErrServiceUnavailable)
	}
	return result, nil
}

func (s *DesignAttestationService) applyOperatorOverride(ctx context.Context, tx storage.Store, designID, approver, reason, principal string) (*DesignOperatorOverrideResult, error) {
	writer, ok := tx.(storage.DesignOperatorOverrideWriter)
	if !ok {
		return nil, fmt.Errorf("transactional design override writer unavailable: %w", model.ErrServiceUnavailable)
	}
	if err := writer.FenceDesignOperatorOverride(ctx); err != nil {
		return nil, err
	}
	design, err := tx.GetDesign(ctx, designID)
	if err != nil {
		return nil, err
	}
	task, err := tx.GetTask(ctx, design.TaskID)
	if err != nil {
		return nil, err
	}
	if err := writer.CheckDesignOperatorOverrideDispatchHold(ctx, task.ID); err != nil {
		if errors.Is(err, model.ErrConflict) {
			return nil, fmt.Errorf("task %[1]s has a dispatch reservation, acquisition or completion lock. For pending or live work, let it settle and retry after ownership is released. Use normal lease recovery for bound locks. For a confirmed unbound legacy lock, stop the project daemon, workers, tool sessions and surviving executors. From the project checkout against this same database, read locked_by with weft tasks get --task-id %[1]s, then run weft tasks unlock_legacy_completion_lock --task-id %[1]s --expected-holder <holder> --agent-id '*coordinator*' --operator <name> --reason <reason> before restarting: %[2]w", task.ID, err)
		}
		return nil, err
	}
	ports := designapproval.PortsFromStore(tx)
	if ports.Overrides == nil {
		return nil, fmt.Errorf("transactional design override reader unavailable: %w", model.ErrServiceUnavailable)
	}
	if task.Status == model.TaskStatusCancelled {
		return nil, fmt.Errorf("cancelled task cannot receive design override: %w", model.ErrInvalid)
	}
	if strings.TrimSpace(design.Content) == "" {
		return nil, fmt.Errorf("design override requires a nonblank stored design: %w", model.ErrInvalid)
	}
	approval, err := designapproval.ResolveDesign(ctx, ports, design)
	if err != nil {
		return nil, err
	}
	if approval.ApprovalValid {
		if record := approval.OperatorOverride; record != nil && record.ApprovedBy == approver && record.Reason == reason && record.OperatorPrincipal == principal {
			return &DesignOperatorOverrideResult{Design: design, Approval: approval}, nil
		}
		return nil, fmt.Errorf("design %s already has valid approval; a different approval requires a new draft revision: %w", design.ID, model.ErrConflict)
	}
	if approval.Rule == "operator_override_evidence_invalid" {
		return nil, fmt.Errorf("design %s has invalid override evidence for this revision: %w", design.ID, model.ErrConflict)
	}

	contextReader, ok := tx.(storage.DesignAttestationContextReader)
	if !ok {
		return nil, fmt.Errorf("design cycle reader unavailable: %w", model.ErrServiceUnavailable)
	}
	cycle, err := contextReader.GetDesignCycleState(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	path, err := operatorOverrideReadinessPath(task, design, cycle)
	if err != nil {
		return nil, err
	}
	bound, err := s.tasks.InTransaction(tx).requiredAuditTransaction()
	if err != nil {
		return nil, err
	}
	process, err := bound.resolveProcessForTask(ctx, task)
	if err != nil {
		return nil, err
	}
	if process != nil && process.Definition.States[string(task.Status)].Terminal {
		return nil, fmt.Errorf("terminal task cannot receive design override: %w", model.ErrInvalid)
	}
	id, err := model.GenerateID()
	if err != nil {
		return nil, err
	}
	revision := designapproval.CurrentRevision(design)
	statusWriter, ok := tx.(storage.DesignApprovalStatusWriter)
	if !ok {
		return nil, fmt.Errorf("transactional design approval writer unavailable: %w", model.ErrServiceUnavailable)
	}
	design, err = statusWriter.ApplyDesignApproval(ctx, design.ID, design.UpdatedAt, nil)
	if err != nil {
		return nil, err
	}
	audit, err := writer.CreateDesignOperatorOverride(ctx, model.DesignOperatorOverride{
		ID: id, TaskID: task.ID, DesignID: design.ID, ApprovedBy: approver, Reason: reason,
		OperatorPrincipal: principal, AuthorityRule: operator.LocalUIDRule, DesignRevision: revision,
		AppliedDesignUpdatedAt: timefmt.Format(design.UpdatedAt),
	})
	if err != nil {
		return nil, err
	}
	if !designapproval.ValidOverride(design, audit) {
		return nil, fmt.Errorf("design override receipt does not match the applied revision: %w", model.ErrConflict)
	}
	for _, target := range path {
		task, err = bound.TransitionTask(ctx, task.ID, TaskTransitionCommand{
			Status: target, ExpectedUpdatedAt: &task.UpdatedAt, ChangedBy: approver,
			Reason: "design operator override " + id, RequireAudit: true,
		})
		if err != nil {
			return nil, err
		}
	}
	return &DesignOperatorOverrideResult{Design: design, Approval: designapproval.Resolution{
		ApprovalSource: model.DesignApprovalOperatorOverride, ApprovalValid: true,
		DesignRevision: designapproval.CurrentRevision(design), OperatorOverride: audit,
	}}, nil
}

func operatorOverrideReadinessPath(task *model.Task, design *model.Design, cycle *model.DesignCycleState) ([]model.TaskStatus, error) {
	refuse := func() ([]model.TaskStatus, error) {
		return nil, fmt.Errorf("task state %q and design state %q cannot receive an operator override; return to the design phase: %w", task.Status, design.Status, model.ErrInvalid)
	}
	if cycle == nil || task.Status == model.TaskStatusCompleted || task.CompletedAt != nil {
		return refuse()
	}
	if design.Status != string(model.DesignStatusDraft) && design.Status != string(model.DesignStatusApproved) {
		return refuse()
	}
	switch task.Status {
	case model.TaskStatusNeedsDesign, model.TaskStatusDesignReady:
		return designReadinessPath(task.Status), nil
	case model.TaskStatusClaimed:
		if cycle.HasDesignOrigin && !cycle.ImplementationStarted {
			return designReadinessPath(task.Status), nil
		}
	}
	if !cycle.HasDesignOrigin || design.Status == string(model.DesignStatusApproved) {
		return nil, nil
	}
	return refuse()
}
