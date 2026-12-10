package designs

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ApplyReviewTransitionParams is the neutral envelope for a post-AI-
// review transition pass. The handler accepts the decision string the
// AI reviewer returned and is responsible for:
//
//  1. Reading the current design row (via DesignReader) to determine
//     fromStatus + decide whether a design status update is needed.
//  2. Issuing the design status update (via DesignUpdater) when the
//     decision moves the design status.
//  3. Issuing the task status transition (via TaskTransitions) ONLY
//     IF the design transition succeeded (or was a no-op). This is
//     the cross-mode invariant that ensures design transitions gate task transitions.
//
// Decision string is case-insensitive; the handler normalizes to
// upper-case before switching. Unknown decisions are a no-op.
type ApplyReviewTransitionParams struct {
	TaskID   string
	Decision string
}

// ApplyReviewTransitionResult describes the design and task outcomes.
// Adapters can surface these outcomes in the review response.
//
// DesignTransitionError captures a non-nil error returned by the
// DesignUpdater. When set, TaskTransitionApplied is guaranteed to be
// false (a failed design transition gates the task).
// The handler does NOT return this as a top-level error — review
// flows are best-effort and the caller decides whether to surface
// the failure to the agent. (Matches the local
// applyDesignReviewTransition + cloud autoTransition* fail-safe
// pattern.)
type ApplyReviewTransitionResult struct {
	DesignTransitionApplied bool
	DesignTransition        string // "from -> to" (empty when not applied)
	DesignTransitionError   error  // non-nil iff the updater failed

	// TaskTransitionApplied means a status edge was written when
	// TaskTransitionReported is true. For a legacy TaskTransitioner it only
	// means the legacy method was called and returned nil.
	TaskTransitionApplied bool
	// TaskTransition contains the reported edges in write order. It is empty
	// for a reported no-op, a skipped call, or a legacy TaskTransitioner.
	TaskTransition string
	// TaskTransitionReported is true when the reporting method was called,
	// including when it returned an empty string or an error.
	TaskTransitionReported bool
}

// ApplyReviewTransition is the shared post-review transition pipeline.
// Both modes (weft-local plugin + the cloud plugin) wire
// this method so the design-then-task sequencing is identical by
// construction.
//
// Invariants (the cross-mode behavioral guarantees):
//
//   - APPROVED + design updater succeeds -> design.draft->approved,
//     task transition fires
//   - APPROVED + design updater FAILS    -> task transition does NOT
//     fire (design-gates-task invariant)
//   - NEEDS_REVISION                     -> no design status change;
//     task transition fires (decision drives task back to needs_design)
//   - REJECTED / CRITICAL_ISSUES         -> design.draft->rejected,
//     task transition does NOT fire
//   - ESCALATE / unknown                 -> no-op
//
// The decision string is normalized to upper-case before switching.
// The DesignReader is required (handler refuses with ErrInvalid if
// nil); DesignUpdater and TaskTransitions are both OPTIONAL — adapters
// that don't wire one half degrade gracefully. A missing design row
// (ErrNotFound) is treated as "no design status to update" rather
// than a hard error so the task transition still fires (matches the
// fail-safe behavior local + cloud already exhibit on GetDesign
// lookup failure).
func (h *Handler) ApplyReviewTransition(ctx context.Context, p ApplyReviewTransitionParams) (*ApplyReviewTransitionResult, error) {
	if h.DesignReader == nil {
		return nil, fmt.Errorf("design_reader is required: %w", ErrInvalid)
	}
	if p.TaskID == "" {
		return nil, fmt.Errorf("task_id is required: %w", ErrInvalid)
	}
	if strings.TrimSpace(p.Decision) == "" {
		return nil, fmt.Errorf("decision is required: %w", ErrInvalid)
	}

	decision := strings.ToUpper(strings.TrimSpace(p.Decision))

	// Decision -> (designTargetStatus, approver, taskTransitionFires)
	var (
		designTargetStatus string
		designApprover     string
		taskShouldFire     bool
	)
	switch decision {
	case "APPROVED":
		designTargetStatus = "approved"
		designApprover = "system:review-service" // purity-allow:forbidden-string:wire-format-audit-identifier-asserted-by-plugins/weft-local/internal/shareddesigns/adapter_test.go:319-renaming-breaks-cross-repo-audit-log-contract
		taskShouldFire = true
	case "REJECTED", "CRITICAL_ISSUES":
		designTargetStatus = "rejected"
		taskShouldFire = false
	case "NEEDS_REVISION":
		// No design status change, but the task transitioner fires to
		// move the task back to needs_design.
		designTargetStatus = ""
		taskShouldFire = true
	default:
		// ESCALATE and unknown decisions are no-ops on both sides.
		return &ApplyReviewTransitionResult{}, nil
	}

	res := &ApplyReviewTransitionResult{}

	// ---- design status transition (when applicable) -----------------
	if designTargetStatus != "" {
		current, err := h.DesignReader.GetDesignByTaskID(ctx, p.TaskID)
		switch {
		case errors.Is(err, ErrNotFound):
			// No design row: nothing to transition on the design side.
			// Fall through to the task transition (matches the cloud
			// fail-safe behavior on GetDesign lookup failure).
		case err != nil:
			// Lookup failure: skip the design transition but DO NOT
			// fail the whole pipeline. The caller logs.
			res.DesignTransitionError = fmt.Errorf("read design: %w", err)
		case current.Status == designTargetStatus:
			// Already at target; skip the update but report it as a
			// successful no-op so the task transition still fires.
			res.DesignTransition = fmt.Sprintf("%s -> %s (no-op)", current.Status, designTargetStatus)
		case h.DesignUpdater == nil:
			// Adapter didn't wire a design updater; nothing to do on
			// the design side. Not an error — the task side proceeds.
		default:
			fromStatus := current.Status
			if fromStatus == "" {
				fromStatus = "draft"
			}
			if updateErr := h.DesignUpdater.UpdateDesignStatus(ctx, p.TaskID, fromStatus, designTargetStatus, designApprover); updateErr != nil {
				res.DesignTransitionError = fmt.Errorf("update design status: %w", updateErr)
			} else {
				res.DesignTransitionApplied = true
				res.DesignTransition = fmt.Sprintf("%s -> %s", fromStatus, designTargetStatus)
			}
		}
	}

	// ---- gate the task transition behind the design side ------------
	// The task transitioner runs ONLY when the design side did not
	// fail. A successful design update OR a clean "no design update was
	// needed" both qualify. A failed design updater call blocks the
	// task transition.
	if res.DesignTransitionError != nil {
		return res, nil
	}
	if !taskShouldFire {
		return res, nil
	}
	if h.TaskTransitions == nil {
		return res, nil
	}
	// Task-side errors remain best-effort. A reporting adapter can still
	// return edges that were committed before a later error.
	if reporter, ok := h.TaskTransitions.(ReportingTaskTransitioner); ok {
		res.TaskTransition, _ = reporter.TransitionTaskAfterReviewReporting(ctx, p.TaskID, decision)
		res.TaskTransitionReported = true
		res.TaskTransitionApplied = res.TaskTransition != ""
		return res, nil
	}
	res.TaskTransitionApplied = h.TaskTransitions.TransitionTaskAfterReview(ctx, p.TaskID, decision) == nil
	return res, nil
}
