package taskpolicy

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/sdlc-contract/authorship"
)

// design_authorship.go implements ADR 0001's authorship-continuity check for
// weft-local.
//
// SHAPE, AND WHY IT IS THIS SHAPE. The DECISION lives once in
// sdlc-contract/authorship, which both SDLC plugins vendor and both pin with
// the same conformance table. This file owns only the weft-local half of the
// job: reading the two facts out of weft-local's own stores and mapping the
// contract's verdict onto weft-local's error vocabulary. The cloud plugin does
// the same against entirely different storage. That split is what keeps the two
// enforcements from drifting, which is what happened last time nothing forced
// them to agree.
//
// It deliberately mirrors RequireReleaseInProgress in this same package: one
// exported Require* function over a narrow store interface, wrapping
// model.ErrInvalid so callers classifying with errors.Is treat it like its
// siblings.

// DesignAuthorReader is the narrow read surface this policy needs: the design
// attached to a task, carrying its approval status and its recorded author.
//
// Declared narrowly (rather than taking storage.Store) so callers can supply a
// fake and so the policy cannot reach for data it has no business reading —
// authorship is a question about the design, not about the task's history.
type DesignAuthorReader interface {
	GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error)
}

// AuthorshipWaiver carries an audited handoff supplied by the caller at the
// point of the claim. It is NOT read from storage here: a waiver authorises a
// specific in-flight action, so it travels with that action, exactly as
// ReleaseTransitionIntent does for a deploy bypass. Reusing the
// design_cleared_by / design_cleared_reason vocabulary rather than inventing a
// second one is ADR 0001 decision 4.
type AuthorshipWaiver struct {
	Actor  string
	Reason string
}

// RequireDesignAuthorIsClaimant enforces that the agent claiming implementation
// work is the agent that authored the approved design.
//
// Returns nil when the claim is permitted (contract outcomes NOT_APPLICABLE,
// MATCH, WAIVED and UNDETERMINED all permit), and an error wrapping
// model.ErrInvalid when it is refused.
//
// # Fail-closed contract
//
// A nil reader is a MISCONFIGURATION, not an absence of evidence, and is
// refused. This mirrors approvedDesignIfRequired, which was fixed for exactly
// this fail-open: it previously returned nil when its store was missing,
// silently disabling design enforcement whenever wiring was wrong. The same
// applies to a read error.
//
// Do NOT be tempted to fold those cases into the contract's UNDETERMINED
// branch. UNDETERMINED means "the evidence was never captured and never can
// be", which is permanent and permitted; a broken store means "the evidence
// may well exist and we failed to read it", which is transient and refused.
// Collapsing them would turn every misconfiguration into a silent bypass.
//
// A task with NO design at all is not this policy's business — that is
// approved_design_if_required's question. Returning nil here keeps a single
// missing design from producing two unrelated refusals.
func RequireDesignAuthorIsClaimant(
	ctx context.Context,
	task *model.Task,
	claimant string,
	designs DesignAuthorReader,
	waiver AuthorshipWaiver,
) error {
	if task == nil {
		return fmt.Errorf("design authorship check received a nil task: %w", model.ErrInvalid)
	}
	if designs == nil {
		return fmt.Errorf(
			"task %s requires a design-authorship check but the design store is unavailable; authorship continuity cannot be verified: %w",
			task.ID, model.ErrInvalid)
	}

	design, err := designs.GetDesignByTaskID(ctx, task.ID)
	if err != nil {
		// A task with no design is the ordinary case for non-design work, and
		// it is NOT an evidence failure — hand it to the contract as "no
		// approved design" and let it return NOT_APPLICABLE.
		if errors.Is(err, model.ErrNotFound) {
			design = nil
		} else {
			return fmt.Errorf("checking design authorship for task %s: %w", task.ID, err)
		}
	}

	evidence := authorship.Evidence{
		TaskID:       task.ID,
		Claimant:     claimant,
		WaiverActor:  waiver.Actor,
		WaiverReason: waiver.Reason,
	}
	if design != nil && design.Status == string(model.DesignStatusApproved) {
		// The APPROVED design row is the authority for both facts the contract
		// consumes. Reading the author off the same row that carries the
		// approval keeps them atomic: there is no window in which an approval
		// is visible but its authorship is not.
		evidence.ApprovedDesignExists = true
		evidence.DesignAuthor = design.Author
	}

	result := authorship.Evaluate(evidence)
	if result.Allow {
		return nil
	}
	return fmt.Errorf("%s: %w", result.Reason, model.ErrInvalid)
}

// EvaluateDesignAuthorship exposes the classification WITHOUT reducing it to
// allow/refuse, for callers that must report WHY a permitted claim was
// permitted — an UNDETERMINED admission and a MATCH are both "allowed" and an
// operator needs to be able to tell them apart. Enforcement callers should use
// RequireDesignAuthorIsClaimant; this exists so the outcome can be logged or
// surfaced rather than silently discarded.
//
// It returns a zero Result and an error under the same fail-closed conditions
// as RequireDesignAuthorIsClaimant.
func EvaluateDesignAuthorship(
	ctx context.Context,
	task *model.Task,
	claimant string,
	designs DesignAuthorReader,
	waiver AuthorshipWaiver,
) (authorship.Result, error) {
	if task == nil {
		return authorship.Result{}, fmt.Errorf("design authorship check received a nil task: %w", model.ErrInvalid)
	}
	if designs == nil {
		return authorship.Result{}, fmt.Errorf(
			"task %s requires a design-authorship check but the design store is unavailable; authorship continuity cannot be verified: %w",
			task.ID, model.ErrInvalid)
	}

	design, err := designs.GetDesignByTaskID(ctx, task.ID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			design = nil
		} else {
			return authorship.Result{}, fmt.Errorf("checking design authorship for task %s: %w", task.ID, err)
		}
	}

	evidence := authorship.Evidence{
		TaskID:       task.ID,
		Claimant:     claimant,
		WaiverActor:  waiver.Actor,
		WaiverReason: waiver.Reason,
	}
	if design != nil && design.Status == string(model.DesignStatusApproved) {
		evidence.ApprovedDesignExists = true
		evidence.DesignAuthor = design.Author
	}
	return authorship.Evaluate(evidence), nil
}
