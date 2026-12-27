package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runstate"
)

// RangeCompletion describes confirmed scoped delivery. Certification is private
// and is set only after the terminal seal and exact task release settle.
type RangeCompletion struct {
	Entry, End      string
	WorkflowSHA256  string
	SourceRevision  uint64
	TerminalReceipt adhoclease.Receipt
	Result          *ResultReference
	certified       bool
}

type rangeReporter struct {
	executor.TaskSource
	authority *adhoclease.Store
	grant     adhoclease.Grant
	binding   adhoclease.TaskBinding
	writer    *runstate.Writer
	plan      worker.WorkflowRangePlan
	mu        sync.Mutex
	lastState string
	terminal  *adhoclease.Operation
}

func (r *rangeReporter) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	states, ok := r.TaskSource.(executor.WorkflowStateReporter)
	if !ok {
		return errors.New("range state acknowledgment unavailable")
	}
	if err := states.EnterWorkflowState(ctx, token, from, to); err != nil {
		return err
	}
	r.mu.Lock()
	r.lastState = to
	r.mu.Unlock()
	return nil
}
func (r *rangeReporter) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	audit, ok := r.TaskSource.(executor.GateEvaluationRecorder)
	if !ok {
		return errors.New("range gate audit unavailable")
	}
	return audit.RecordGateEvaluation(ctx, record)
}
func (r *rangeReporter) RecordStepTiming(ctx context.Context, record executor.StepTimingRecord) error {
	steps, ok := r.TaskSource.(executor.StepTimingRecorder)
	if !ok {
		return errors.New("range step timing unavailable")
	}
	return steps.RecordStepTiming(ctx, record)
}
func (r *rangeReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(r.grant.Binding()) || token != r.grant.Run.Lease.Token {
		return executor.ErrInvalidRunBinding
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastState != r.plan.Range.End || r.terminal != nil || result.WorkspaceResultRef == nil || r.writer == nil {
		return errors.New("range completion lacks acknowledged boundary or validated result")
	}
	op, err := adhoclease.NewOperation("complete", result)
	if err != nil {
		return err
	}
	err = r.authority.SubmitRangeTerminal(ctx, r.grant, op, func(conn *sql.Conn) error {
		if err := r.authority.CheckRangeBinding(ctx, conn, r.grant, r.binding); err != nil {
			return err
		}
		return r.writer.SealRange(ctx, conn, r.plan.Range.Entry, r.plan.Range.End, *result.WorkspaceResultRef, r.authority.Receipt(r.grant, op))
	})
	if err == nil {
		r.terminal = &op
	}
	return err
}
func (r *rangeReporter) settle(ctx context.Context, binding adhoclease.TaskBinding, release adhoclease.Operation) (*RangeCompletion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.terminal == nil {
		return nil, errors.New("range terminal seal unavailable")
	}
	receipt := r.authority.Receipt(r.grant, *r.terminal)
	if err := r.authority.SettleRange(ctx, r.grant, binding, receipt, release, func(conn *sql.Conn) error { return r.writer.ReadyRange(ctx, conn, receipt) }); err != nil {
		return nil, &executor.RunStateRecoveryError{Err: err}
	}
	h, err := r.writer.RangeHandoff(ctx, r.grant.Run.RunID)
	if err != nil {
		return nil, &executor.RunStateRecoveryError{Err: err}
	}
	return &RangeCompletion{Entry: h.Entry, End: h.End, WorkflowSHA256: h.Context.Workflow.SHA256, SourceRevision: h.Revision, TerminalReceipt: receipt, Result: &ResultReference{Kind: "git_branch", RepositoryLocator: h.Result.RepositoryCommonDir, RefName: h.Result.Branch, BaseCommit: h.Result.BaseCommit, HeadCommit: h.Result.HeadCommit}, certified: true}, nil
}
