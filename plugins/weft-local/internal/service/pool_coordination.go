package service

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"time"

	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// PoolCoordination applies verified commands using the same writer as ad hoc
// reservation. The caller supplies the already authenticated scope and deadline.
type PoolCoordination struct {
	Store       storage.Store
	Tasks       *TaskService
	Now         func() time.Time
	AfterWriter func(context.Context, coord.PoolOperationRef) error
}

func (p PoolCoordination) Contract(ctx context.Context, req coord.PoolContractRequest, scope coord.PoolScope) (coord.PoolContractResult, error) {
	out := coord.PoolContractResult{Version: coord.Version, Scope: scope}
	if req.TaskRef == "" {
		return out, nil
	}
	err := storage.ReadTx(ctx, p.Store, func(tx storage.Store) error {
		var e error
		out.Task, e = sqlite.ReadPoolTask(ctx, tx, req.TaskRef)
		return e
	})
	return out, err
}

func (p PoolCoordination) Inspect(ctx context.Context, ref coord.PoolOperationRef) (coord.PoolReceipt, error) {
	var receipt coord.PoolReceipt
	err := storage.ReadTx(ctx, p.Store, func(tx storage.Store) error {
		var e error
		receipt, e = sqlite.ReadPoolReceipt(ctx, tx, ref)
		return e
	})
	return receipt, err
}

func (p PoolCoordination) Cancel(ctx context.Context, ref coord.PoolOperationRef) (coord.PoolReceipt, error) {
	return p.write(ctx, ref, func(storage.Store) (*coord.PoolResult, string, []byte, error) {
		return nil, "", nil, nil
	})
}

func (p PoolCoordination) Apply(ctx context.Context, c coord.PoolCommand, deadline string) (coord.PoolReceipt, error) {
	return p.write(ctx, c.Ref, func(tx storage.Store) (*coord.PoolResult, string, []byte, error) {
		until, err := timefmt.Parse(deadline)
		if err != nil {
			return nil, "", nil, err
		}
		if !p.Now().Before(until) {
			return nil, "", nil, &sqlite.PoolRefusalError{Code: coord.AuthorityExpired}
		}
		task, err := tx.GetTask(ctx, c.Ref.TaskRef)
		if err != nil {
			return nil, "", nil, err
		}
		if timefmt.Format(task.UpdatedAt) != c.Ref.TaskRevision {
			return nil, "", nil, &sqlite.PoolRefusalError{Code: coord.RevisionChanged}
		}
		result, undo, err := p.effect(ctx, tx, c, task)
		if err != nil {
			return nil, "", nil, err
		}
		task, err = tx.GetTask(ctx, task.ID)
		if err != nil {
			return nil, "", nil, err
		}
		return result, timefmt.Format(task.UpdatedAt), undo, nil
	})
}

func (p PoolCoordination) write(ctx context.Context, ref coord.PoolOperationRef, effect func(storage.Store) (*coord.PoolResult, string, []byte, error)) (coord.PoolReceipt, error) {
	var receipt coord.PoolReceipt
	err := p.Store.WithTx(ctx, func(tx storage.Store) error {
		var err error
		receipt, err = sqlite.ReadPoolReceipt(ctx, tx, ref)
		if err != nil || receipt.Disposition != coord.Absent {
			return err
		}
		if p.AfterWriter != nil {
			if err := p.AfterWriter(ctx, ref); err != nil {
				return err
			}
		}
		if err := sqlite.AdhocSavepoint(ctx, tx, true); err != nil {
			return err
		}
		result, revision, undo, err := effect(tx)
		switch {
		case err != nil:
			code := poolRefusal(err)
			if code == "" {
				return err
			}
			if err := sqlite.AdhocSavepoint(ctx, tx, false); err != nil {
				return err
			}
			receipt.Disposition, receipt.Refusal = coord.Refused, &coord.PoolRefusal{Code: code}
		case result == nil:
			receipt.Disposition = coord.Cancelled
		default:
			receipt.Disposition, receipt.Result, receipt.ResultRevision = coord.Applied, result, revision
		}
		return sqlite.PutPoolReceipt(ctx, tx, receipt, undo)
	})
	return receipt, err
}

func poolRefusal(err error) coord.PoolRefusalCode {
	var refusal *sqlite.PoolRefusalError
	var protocol *transport.ProtocolError
	switch {
	case errors.As(err, &refusal):
		return refusal.Code
	case errors.As(err, &protocol) && protocol.Code == transport.ProtocolCodeConflict,
		errors.Is(err, model.ErrConflict), errors.Is(err, model.ErrForbidden),
		errors.Is(err, model.ErrInvalid), errors.Is(err, model.ErrNotFound):
		return coord.PolicyRefused
	default:
		return ""
	}
}

func (p PoolCoordination) effect(ctx context.Context, tx storage.Store, c coord.PoolCommand, task *model.Task) (*coord.PoolResult, []byte, error) {
	ref := c.Ref
	if ref.Kind == coord.KindAdopt {
		result, err := sqlite.AdoptPoolRun(ctx, tx, c)
		return result, nil, err
	}
	tasks := p.Tasks.InTransaction(tx).bindAdmittedPolicies()
	actor := ref.Grant.WorkerID
	result := new(coord.PoolResult)
	switch ref.Kind {
	case coord.KindLock:
		undo, err := sqlite.AdmitPoolLock(ctx, tx, c, func(old string) error {
			if old != "" {
				if err := tasks.ReclaimCompletionLockClaim(ctx, task.ID, old, actor); err != nil {
					return err
				}
			}
			_, err := tasks.AdoptRedispatchClaim(ctx, task.ID, actor, "adopted redispatch claim for completion lock")
			return err
		})
		result.Lock = &coord.PoolLockRef{RowKey: ref.RowKey, RunID: ref.Run.RunID, Grant: *ref.Grant, Receipt: ref.Receipt()}
		return result, undo, err
	case coord.KindAck:
		if _, err := sqlite.RequirePoolLock(ctx, tx, ref, c.Ack.Lock); err != nil {
			return nil, nil, err
		}
		var claimedFrom model.TaskStatus
		if task.ClaimedBy == "" {
			if _, err := tasks.ClaimForCompletionLock(ctx, task.ID, actor); err != nil {
				return nil, nil, err
			}
			claimedFrom = task.Status
		}
		if err := tasks.BeginPoolDispatchedWork(ctx, task.ID, actor, ref.Grant.ExecutionID, claimedFrom); err != nil {
			return nil, nil, err
		}
		result.Ack = &coord.AckResult{ExecutionID: ref.Grant.ExecutionID}
		return result, nil, nil
	case coord.KindProgress:
		if _, err := sqlite.RequirePoolLock(ctx, tx, ref, c.Progress.Lock); err != nil {
			return nil, nil, err
		}
		var err error
		switch {
		case c.Progress.Workflow != nil:
			err = tasks.EnterWorkflowState(ctx, task.ID, actor, c.Progress.Workflow.From, c.Progress.Workflow.State)
		case c.Progress.Gate != nil:
			err = tasks.RecordGateEvaluation(ctx, task.ID, actor, *c.Progress.Gate)
		default:
			_, err = tasks.LogProgress(ctx, task.ID, actor, c.Progress.Percentage, c.Progress.Message)
		}
		result.Progress = &coord.ProgressResult{Percentage: c.Progress.Percentage}
		return result, nil, err
	case coord.KindComplete, coord.KindFail, coord.KindEscalate:
		terminal, err := p.terminal(ctx, tx, tasks, c, task)
		result.Terminal = terminal
		return result, nil, err
	case coord.KindRelease:
		err := sqlite.ReleasePoolLock(ctx, tx, c, func(locker, claimant, assignee string, claimedAt *time.Time, compensate bool) error {
			if compensate {
				if _, err := tasks.ApplyTaskLifecycle(ctx, task.ID, TaskLifecycleCommand{
					ClaimedBy: &claimant, ClaimedAt: &claimedAt, AssignedTo: &assignee,
					ExpectedUpdatedAt: &task.UpdatedAt, ChangedBy: actor,
				}); err != nil {
					return err
				}
			}
			_, err := tasks.UpdateData(ctx, task.ID, TaskDataUpdate{Fields: TaskDataFields{LockedBy: &locker}})
			return err
		})
		result.Release = &coord.ReleaseResult{Lock: c.Release.Lock, Mode: c.Release.Mode}
		return result, nil, err

	default:
		return nil, nil, model.ErrInvalid
	}
}

func (p PoolCoordination) terminal(ctx context.Context, tx storage.Store, tasks *TaskService, c coord.PoolCommand, task *model.Task) (*coord.TerminalResult, error) {
	ref := c.Ref
	actor := ref.Grant.WorkerID
	switch ref.Kind {
	case coord.KindComplete:
		if _, err := sqlite.RequirePoolLock(ctx, tx, ref, c.Complete.Lock); err != nil {
			return nil, err
		}
		_, err := tasks.Complete(ctx, task.ID, actor, c.Complete.Result.Output)
		return &coord.TerminalResult{ResultRef: c.Complete.Result.WorkspaceResultRef}, err
	case coord.KindFail:
		if _, err := sqlite.RequirePoolLock(ctx, tx, ref, c.Fail.Lock); err != nil {
			return nil, err
		}
		problem, err := sqlite.EnvironmentFailure(c.Fail.Reason)
		if err != nil {
			return nil, err
		}
		_, err = tasks.FailTask(ctx, task.ID, TaskClaimClearIntent{Reason: c.Fail.Reason, ChangedBy: actor, ExpectedUpdatedAt: &task.UpdatedAt})
		if err == nil && problem != nil {
			err = sqlite.RecordEnvironmentProblem(ctx, tx, sqlite.EnvironmentTerminal{
				Source: "coordinated", Root: ref.Scope.ProjectRoot, TaskID: task.ID, RunID: ref.Run.RunID, Attempt: ref.Grant.Attempt,
				ExecutionID: ref.Grant.ExecutionID, Generation: strconv.FormatInt(ref.Grant.Generation, 10), Operation: ref.OperationID,
			}, *problem, p.Now())
		}
		return &coord.TerminalResult{}, err
	default:
		ctx, err := sqlite.AuthorizePoolTerminal(ctx, tx, ref, c.Escalate.Lock)
		if err != nil {
			return nil, err
		}
		event := c.Escalate.Event
		event.Metadata = maps.Clone(event.Metadata)
		if event.Metadata == nil {
			event.Metadata = map[string]string{}
		}
		event.Metadata["run_id"] = ref.Run.RunID
		_, pending, err := storage.FreezeEscalationIntent(task.ID, ref.Scope.ProjectRoot, ref.OperationID, event, p.Now())
		if err != nil {
			return nil, err
		}
		_, err = tasks.PauseTaskWithEscalation(ctx, task.ID, TaskPauseEscalationCommand{
			Reason: event.Question, Force: true, ChangedBy: actor, ExpectedUpdatedAt: &task.UpdatedAt, Pending: pending,
		})
		return &coord.TerminalResult{PauseID: pending.PauseID}, err
	}
}
