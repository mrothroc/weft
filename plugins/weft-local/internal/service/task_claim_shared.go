package service

import (
	"context"
	"errors"

	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/serviceapi"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

// ClaimWaiver is the service-facing spelling of the shared handler's neutral
// one-claim handoff intent.
type ClaimWaiver = shared.ClaimWaiver

// ClaimAuthorshipSummary reports every evaluated, admitted authorship outcome.
type ClaimAuthorshipSummary = shared.ClaimAuthorshipSummary

// ClaimReceipt carries optional response metadata out of TaskService.Claim
// without changing its long-standing *model.Task return type.
type ClaimReceipt struct {
	fixHistory string
	Authorship *ClaimAuthorshipSummary
}

// ReleaseClaimWaiver is one action's release-state exception.
type ReleaseClaimWaiver struct {
	ApprovedBy string
	Reason     string
}

func WithReleaseClaimWaiver(w ReleaseClaimWaiver) ClaimOption {
	return func(o *claimOptions) { o.releaseWaiver = w }
}

func (w ReleaseClaimWaiver) normalize() (taskaudit.ApprovalPair, error) {
	return taskpolicy.NormalizeReleaseClaimApproval(taskaudit.ApprovalPair(w))
}

type claimOptions struct {
	releaseWaiver ReleaseClaimWaiver
	waiver        ClaimWaiver
	receipt       *ClaimReceipt
}

// ClaimOption configures one TaskService.Claim invocation. Variadic options
// preserve every existing three-argument call while keeping waiver intent on
// the action rather than on the caller's identity.
type ClaimOption func(*claimOptions)

// WithClaimWaiver attaches an audited authorship handoff to one claim.
func WithClaimWaiver(w ClaimWaiver) ClaimOption {
	return func(o *claimOptions) { o.waiver = w }
}

// WithClaimReceipt captures evaluated claim metadata for response surfaces.
func WithClaimReceipt(receipt *ClaimReceipt) ClaimOption {
	return func(o *claimOptions) { o.receipt = receipt }
}

// WithClaimAuthorshipEnforcement opts a TaskService into refusing a contract
// authorship verdict that does not allow the claim. The default is observe
// mode because daemon claims identify the worker, and a later worker may be a
// genuine mismatch with the worker that authored the design.
func WithClaimAuthorshipEnforcement() TaskServiceOption {
	return func(s *TaskService) { s.enforceClaimAuthorship = true }
}

// evaluateClaimAuthorship keeps evidence collection plugin-owned and maps the
// cross-plugin contract onto the leaf DTO consumed by the local shared-handler
// adapter.
//
// Observe mode relaxes only a successfully-evaluated verdict: it reports the
// real Outcome and Reason but sets Allow=true. A nil reader or a store error is
// still returned and therefore refused. Treating evidence unavailability as
// observation would silently disable the control on precisely the failures
// operators need to distinguish from historical UNDETERMINED evidence.
func (s *TaskService) evaluateClaimAuthorship(ctx context.Context, task *model.Task, claimant string, waiver ClaimWaiver) (serviceapi.ClaimAuthorshipResult, error) {
	designs := s.deps.Claim.DesignAuthors
	if store, ok := designs.(storage.Store); ok {
		ports := designapproval.PortsFromStore(store)
		if ports.Overrides != nil {
			designs = claimDesignAuthority{ports: ports}
		}
	}
	res, err := taskpolicy.EvaluateDesignAuthorship(
		ctx,
		task,
		claimant,
		designs,
		taskpolicy.AuthorshipWaiver{Actor: waiver.Actor, Reason: waiver.Reason},
	)
	if err != nil {
		return serviceapi.ClaimAuthorshipResult{}, err
	}
	allow := res.Allow
	if !s.enforceClaimAuthorship {
		allow = true
	}
	return serviceapi.ClaimAuthorshipResult{
		Allow:   allow,
		Outcome: string(res.Outcome),
		Reason:  res.Reason,
	}, nil
}

// checkClaimTransition preserves the local Claim contract for custom process
// definitions that intentionally omit the shared "claimed" state. The old
// lane skipped transition validation in that case; all other paths still run
// TaskService's process/orchestrator-aware checkTransition unchanged.
func (s *TaskService) checkClaimTransition(ctx context.Context, task *model.Task, to model.TaskStatus) error {
	if rp, err := s.resolveProcessForTask(ctx, task); err == nil && rp != nil {
		if _, hasClaimed := rp.Definition.States[string(model.TaskStatusClaimed)]; !hasClaimed {
			return nil
		}
	}
	return s.checkTransition(ctx, task, to)
}

func (s *TaskService) claimThroughSharedHandler(ctx context.Context, taskID, agentID string, waiver ClaimWaiver, approvals ...taskaudit.ApprovalPair) (*model.Task, *ClaimAuthorshipSummary, error) {
	var approval taskaudit.ApprovalPair
	if len(approvals) != 0 {
		approval = approvals[0]
	}
	ctx = taskpolicy.WithReleaseClaimApproval(ctx, approval)
	deps := sharedtasks.LocalDeps{
		ReleaseClaimApproval: approval,
		TaskStore:            s.deps.CRUD.Store,
		LifecycleStore:       s.deps.Lifecycle.LifecycleStore,
		StatusLogStore:       s.deps.Audit.StatusLog,
		WorkLogStore:         s.deps.Audit.WorkLog,
		AgentStore:           s.deps.Lifecycle.AgentStore,
		ProjectStore:         s.deps.Process.ProjectStore,
		ProcessResolver:      s.deps.Process.ProcessResolver,
		TransitionCheck:      s.checkClaimTransition,
		ClaimAuthorshipCheck: s.evaluateClaimAuthorship,
	}
	// TaskService historically runs the prerequisite policy itself only when
	// no Orchestrator is present; otherwise the transition check owns process
	// preconditions. Preserve that division so delegation does not double-gate.
	if s.deps.Process.Orchestrator == nil && s.deps.Process.PrerequisitePolicy != nil {
		deps.PrerequisiteCheck = s.deps.Process.PrerequisitePolicy.CheckPrerequisites
	}

	h := sharedtasks.New(deps)
	claimResult, err := h.Claim(ctx, taskID, shared.Actor{AgentID: agentID}, shared.WithClaimWaiver(waiver))
	if err != nil {
		return nil, nil, claimModelError(err)
	}

	// The shared handler intentionally returns only its neutral lifecycle view.
	// TaskService.Claim has always returned the complete plugin model, so read
	// the updated row back rather than silently dropping description, journey,
	// priority, and other non-lifecycle fields from existing callers.
	updated, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	return updated, claimResult.Authorship, nil
}

// claimModelError preserves the shared handler's operator-facing message while
// restoring the model sentinel classes TaskService callers have always used.
// The multi-error unwrap retains both classifications for adapter callers.
func claimModelError(err error) error {
	if err == nil {
		return nil
	}
	var modelErr error
	switch {
	case errors.Is(err, shared.ErrNotFound):
		modelErr = model.ErrNotFound
	case errors.Is(err, shared.ErrConflict):
		modelErr = model.ErrConflict
	case errors.Is(err, shared.ErrInvalid):
		modelErr = model.ErrInvalid
	case errors.Is(err, shared.ErrForbidden):
		modelErr = model.ErrForbidden
	default:
		return err
	}
	return claimSentinelError{message: err.Error(), causes: []error{err, modelErr}}
}

type claimSentinelError struct {
	message string
	causes  []error
}

func (e claimSentinelError) Error() string   { return e.message }
func (e claimSentinelError) Unwrap() []error { return e.causes }

// claimDesignAuthority presents the current governing artifact to the
// authorship contract. Raw imported or historical status alone has no authority.
type claimDesignAuthority struct {
	ports designapproval.Ports
}

func (r claimDesignAuthority) GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error) {
	design, err := r.ports.Designs.GetDesignByTaskID(ctx, taskID)
	if err != nil || design == nil || design.Status != string(model.DesignStatusApproved) {
		return design, err
	}
	approval, err := designapproval.ResolveDesign(ctx, r.ports, design)
	if err != nil {
		return nil, err
	}
	if !approval.ApprovalValid {
		return nil, model.ErrNotFound
	}
	return design, nil
}
