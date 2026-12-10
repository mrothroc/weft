package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// AdoptRedispatchClaim transfers ownership of a task that `daemon redispatch`
// reopened under the shared RedispatchClaimant sentinel to the agent that is
// about to execute it (the leasing worker's registered worker_id).
//
// WHY THIS EXISTS. Redispatch reopens a task to in_progress to satisfy the
// lifecycle invariant that an owned status carries a non-empty claimed_by, but
// the orchestrator cannot know the worker identity — the worker id is minted
// per worker process, after redispatch returns. The reopened claim is therefore
// a RESERVATION, not an owner. Until it is transferred, every ownership-gated
// write the resumed worker makes (gate-evaluation audit, progress, output,
// completion, and the completion lock) is refused with "owner mismatch", which
// silently discarded the resumed run's entire gate-evaluation audit trail.
//
// The guard that refused those writes is CORRECT and stays exactly as it is:
// the audit must be attributable to the task's owner. The fix is to make the
// owner true, which is this method — never to relax the comparison.
//
// NO-OP CONTRACT (deliberately narrow):
//   - an unclaimed task is left alone: a FIRST run establishes ownership through
//     the ordinary claim path, and adoption must not shortcut it;
//   - a task whose non-empty claim is held by anyone other than the sentinel is
//     left alone: this method never displaces a real owner;
//   - a task outside an owned status (claimed/in_progress) is left alone.
//
// The transfer is a single service-owned lifecycle write with the same field
// effect as a forced Transition to the task's current status (claimed_by,
// assigned_to and claimed_at are rewritten; the status is unchanged), plus a
// work-log event so the handoff is AUDITABLE rather than a silent re-claim
// (ADR 0001 decision 4). It is IDEMPOTENT: once adopted, the claim is no longer
// the sentinel, so a second call takes the sentinel no-op branch above and
// reports false. The reservation itself is refused as an adopter — a reservation
// is not an owner, and adopting into it would write a claim event for a
// non-owner.
//
// A MISSING TASK ROW is a no-op, not an error. A task_queue row can exist with
// no tasks row (raw/legacy enqueue; pinned by TestDaemonWorker_LeaseGoldenWire),
// and that is not a redispatch mismatch — there is simply no claim to adopt, and
// the lease must behave exactly as it did before this method existed. Only a
// real storage/service failure is returned, so the caller can fail LOUDLY on the
// case that would otherwise silently lose the audit trail.
//
// CALLER CONTRACT: the worker completion-lock handler calls this inside the
// same guarded transaction as claim validation, LockedBy and audit. The claim
// service stays free of queue coupling; the transaction owner supplies exact
// acquisition authority. A lock refusal must roll back this adoption as well.

func (s *TaskService) AdoptRedispatchClaim(ctx context.Context, taskID, agentID, reason string) (bool, error) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return false, fmt.Errorf("adopting a redispatch claim requires a non-empty agent: %w", model.ErrInvalid)
	}
	if agentID == daemonproto.RedispatchClaimant {
		// The sentinel is a RESERVATION, not an owner. Adopting into it would be a
		// no-op write plus a claim work-log event attributed to a non-owner, so it
		// is refused loudly rather than silently reported as not-adopted.
		return false, fmt.Errorf("a redispatch reservation must be adopted by a real owner, not by the reservation itself: %w", model.ErrInvalid)
	}
	current, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if current.ClaimedBy != daemonproto.RedispatchClaimant {
		return false, nil
	}
	if !isRecoverableStaleClaim(current) {
		// Only an active (claimed/in_progress) task can carry a live
		// reservation; anything else is not ours to rewrite.
		return false, nil
	}

	patch := transitionLifecyclePatch(current.Status, current.Status, current.UpdatedAt, agentID, nil)
	if _, err := s.updateTaskLifecycle(ctx, taskID, patch); err != nil {
		return false, err
	}
	if err := s.taskAuditor().logWorkEvent(ctx, taskID, agentID, model.WorkLogEventClaim, reason); err != nil {
		return false, err
	}
	return true, nil
}
