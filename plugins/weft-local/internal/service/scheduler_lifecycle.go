package service

import (
	"context"
	"fmt"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ApplySchedulerLifecycle supplies domain policy to the existing receipt writer.
// It never decides acquisition equality or writes receipt/authority rows.
func (s *TaskService) ApplySchedulerLifecycle(ctx context.Context, port storage.SchedulerLifecycleStore, p daemonproto.SchedulerLifecycleApplyParams, now func() time.Time) (daemonproto.SchedulerLifecycleApplyResult, error) {
	return port.ApplySchedulerLifecycle(ctx, p, now, func(tx storage.Store, r *daemonproto.SchedulerLifecycleReceipt) error {
		bound, err := s.InTransaction(tx).requiredAuditTransaction()
		if err != nil {
			return err
		}
		bound.requireLifecycleAudit = true

		id := p.Acquisition.TaskID
		current, err := tx.GetTask(ctx, id)
		if err != nil {
			return err
		}
		actor := current.ClaimedBy // The admitted provider head already bound this claim.
		c := p.Command
		switch c.Kind {
		case "complete":
			_, err = bound.Complete(ctx, id, actor, *c.Summary)
		case "fail":
			_, err = bound.FailTask(ctx, id, TaskClaimClearIntent{Reason: *c.Reason, Force: true, ChangedBy: actor})
		case "progress":
			_, err = bound.LogProgress(ctx, id, actor, *c.Percentage, *c.Notes)
		case "workflow_state":
			err = bound.EnterWorkflowState(ctx, id, actor, *c.From, *c.State)
			r.State = c.State
		case "gate_evaluation":
			if c.Record.TaskID != id {
				return fmt.Errorf("gate record does not match acquisition: %w", model.ErrInvalid)
			}
			err = bound.RecordGateEvaluation(ctx, id, actor, *c.Record)
		case "session_begin":
			if err := bound.BeginDispatchedWork(ctx, id, actor, "scheduler:"+p.Acquisition.AcquisitionID); err != nil {
				return err
			}
			if r.SessionID != nil {
				return nil
			}
			var sess *model.WorkSession
			sess, _, err = NewWorkSessionService(tx).BeginOrResume(ctx, model.BeginWorkSession{TaskID: id, RepoRoot: p.Acquisition.RepoRoot, AgentID: actor + ":scheduler:" + p.Acquisition.AcquisitionID, ExecutionSource: "daemon.scheduler", Metadata: map[string]string{"executor": *c.ExecutorName}})
			if err == nil {
				r.SessionID = &sess.ID
			}
		case "escalate":
			pause, ok := tx.(storage.EscalationPauseStore)
			if !ok {
				return fmt.Errorf("scheduler escalation requires atomic intent storage: %w", model.ErrServiceUnavailable)
			}
			bound.escalationPause = pause
			_, pending, e := storage.FreezeEscalationIntent(id, p.Acquisition.RepoRoot, p.EffectID, *c.Event, r.AcknowledgedAt)
			if e != nil {
				return e
			}
			_, err = bound.PauseTaskWithEscalation(ctx, id, TaskPauseEscalationCommand{Reason: "scheduler escalated task", Force: true, ChangedBy: actor, Pending: pending})
			r.PauseID = &pending.PauseID
		default:
			return model.ErrInvalid
		}
		return err
	})
}

// ReleaseAudited uses the existing Release policy and required audit binding in
// the caller's admitted transaction. Audit failure rolls back its authority
// changes along with the claim; no separate lifecycle mutation path is used.
func (s *TaskService) ReleaseAudited(ctx context.Context, id, actor, reason string) (*model.Task, error) {
	bound, err := s.requiredAuditTransaction()
	if err != nil {
		return nil, err
	}
	if bound.deps.Audit.WorkLog == nil {
		return nil, fmt.Errorf("required_work_audit_store_required: %w", model.ErrInvalid)
	}
	bound.requireLifecycleAudit = true
	return bound.Release(ctx, id, actor, reason)
}
