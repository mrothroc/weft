package sqlite

import (
	"context"
	"slices"
	"strconv"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Only the current writer's validated operation installs this unexported proof.
// It never lives in caller context or survives the typed mutation callback.
type dispatchReservationScope struct {
	task, root string
	source     *dispatchAuthority
}

type dispatchMutationProof struct {
	reservation *dispatchReservationScope
	authority   *dispatchAuthority
	operation   string
	binding     daemonproto.DispatchLifecycleBinding
	handle      daemonproto.DispatchLifecycleHandle
}
type dispatchMutationQuery struct {
	querier
	proof *dispatchMutationProof
}

func (t *txStore) dispatchQuery() querier {
	return dispatchMutationQuery{querier: t.tx, proof: t.dispatchMutation}
}
func parseDispatchGeneration(raw string) (int64, error) { return strconv.ParseInt(raw, 10, 64) }
func (t *txStore) dispatchTaskMutation(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams, h dispatchHead, found map[string]bool, mutate func(storage.Store) error) error {
	reopen := p.Command.Kind == "reopen"
	if reopen && h.phase != "open" || !reopen && (h.phase != "rejecting" || !found["reopen"] || !h.ownsTask) {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	task, err := t.GetTask(ctx, p.Binding.TaskID)
	if err != nil {
		return err
	}
	if reopen && task.Status != model.TaskStatusEscalated || !reopen && (task.Status != model.TaskStatusInProgress || task.ClaimedBy != hostproto.RedispatchClaimant) {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	reservation, _, err := readDispatchReservation(ctx, t.tx, p.Binding.PreparationID)
	if err != nil || reservation.State != "bound" || reservation.RunID == nil || *reservation.RunID != p.Binding.RunID || reservation.SessionID != p.Binding.SessionID {
		return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	holds, err := competingDispatchTaskHolds(ctx, t.tx, task.ID, submissionAuthority(p.Binding, p.Handle, p.ExpectedProviderNamespace))
	if err != nil {
		return err
	}
	if holds != 0 || task.LockedBy != "" {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	if reopen {
		if _, err = t.tx.ExecContext(ctx, `UPDATE dispatch_lifecycle_handles SET owns_task=1 WHERE authority_kind='submission' AND authority_id=? AND authority_scope=? AND operation_key=?`, p.Binding.AuthorityID, p.Binding.Scope, p.Binding.AdmissionKey); err != nil {
			return err
		}
	}
	t.dispatchMutation = &dispatchMutationProof{binding: p.Binding, handle: p.Handle}
	defer func() { t.dispatchMutation = nil }()
	return t.decisionTaskMutation(ctx, p, mutate)
}

// The final UPDATE enforces ownership atomically even for root-store callers.
// Data-only writes may preserve lifecycle fields; only a private validated
// transaction proof permits changing them while owns_task is set.
func assertDispatchTaskLifecycleOwner(q querier, id string) (string, []any) {
	return assertDispatchTaskScopeOwner(dispatchOperationQuery(q, "grant", "release", "complete", "fail", "escalate", "workflow_state"), id)
}
func dispatchOperationQuery(q querier, allowed ...string) querier {
	if scoped, ok := q.(dispatchMutationQuery); ok && scoped.proof != nil && scoped.proof.authority != nil && !slices.Contains(allowed, scoped.proof.operation) {
		return scoped.querier
	}
	return q
}

// A preliminary reservation owns only its admitted session slot, not the task.
// Its private writer proof never authorizes a task mutation or progress append.
func assertDispatchSessionBeginOwner(q querier, task, root string) (string, []any) {
	if scoped, ok := q.(dispatchMutationQuery); ok && scoped.proof != nil && scoped.proof.reservation != nil {
		slot := scoped.proof.reservation
		if slot.task == task && slot.root == root {
			predicate := `NOT EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.task_id=tasks.id AND dh.authority_kind='task_execution' AND ` + dispatchTaskHeldSQL("dh.") + `)`
			if slot.source != nil {
				match, args := dispatchProofMatch(*slot.source)
				return `(` + predicate + ` OR EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.task_id=tasks.id AND ` + match + `))`, args
			}
			return predicate, nil
		}
	}
	return assertDispatchTaskScopeOwner(dispatchOperationQuery(q, "session_begin"), task)
}

func assertDispatchTaskScopeOwner(q querier, id string) (string, []any) {
	predicate := `NOT EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.task_id=tasks.id AND (dh.owns_task=1 OR (dh.authority_kind='task_execution' AND dh.holder_kind='scheduler')))`
	scoped, ok := q.(dispatchMutationQuery)
	if !ok || scoped.proof == nil {
		return predicate, nil
	}
	p := scoped.proof
	if p.authority != nil {
		a := p.authority
		if a.operation != id {
			return predicate, nil
		}
		match, args := dispatchProofMatch(*a)
		return `(` + predicate + ` OR EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.task_id=tasks.id AND ` + match + `))`, args
	}
	if p.binding.TaskID != id {
		return predicate, nil
	}
	b, h := p.binding, p.handle
	match, args := dispatchProofMatch(submissionAuthority(b, h, ""))
	return `(` + predicate + ` OR EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.task_id=tasks.id AND dh.owns_task=1 AND dh.run_id=? AND ` + match + `))`, append([]any{b.RunID}, args...)
}

func dispatchProofMatch(a dispatchAuthority) (string, []any) {
	gen, _ := parseDispatchGeneration(a.handle.Generation)
	return `dh.authority_kind=? AND dh.authority_id=? AND dh.authority_scope=? AND dh.operation_key=? AND dh.generation=? AND dh.claim_id=? AND dh.handle_token=?`, []any{a.kind, a.authority, a.scope, a.operation, gen, a.handle.ClaimID, a.handle.Token}
}
func assertDispatchSessionOwner(q querier) (string, []any) {
	predicate := `NOT EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.authority_kind='task_execution' AND dh.holder_kind='scheduler' AND dh.session_id=work_sessions.id)`
	if scoped, ok := q.(dispatchMutationQuery); ok && scoped.proof != nil && scoped.proof.authority != nil {
		match, args := dispatchProofMatch(*scoped.proof.authority)
		return `(` + predicate + ` OR EXISTS(SELECT 1 FROM dispatch_lifecycle_handles dh WHERE dh.session_id=work_sessions.id AND ` + match + `))`, args
	}
	return predicate, nil
}
