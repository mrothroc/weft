package storage

import (
	"context"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// SchedulerDispatchStore extends the existing dispatch authority writer. The
// release callback receives only its already-admitted native transaction.
type SchedulerDispatchStore interface {
	SchedulerDispatchContract(context.Context) (daemonproto.SchedulerDispatchContractResult, error)
	CancelSchedulerDispatch(context.Context, daemonproto.SchedulerDispatchCancelParams, func() time.Time, func(Store) error) (daemonproto.SchedulerDispatchCancelResult, error)
	ReconcileSchedulerDispatch(context.Context, daemonproto.SchedulerDispatchReconcileParams, func() time.Time, SchedulerDispatchRelease) (daemonproto.SchedulerDispatchReconcileResult, error)
	TransferSchedulerDispatch(context.Context, daemonproto.SchedulerDispatchTransferParams, func() time.Time, func(Store) error) (daemonproto.SchedulerDispatchTransferResult, error)
}

// SchedulerDispatchFeedbackStore is served only by the already guarded native
// worker transaction. Ordinary callers cannot manufacture terminal authority.
type SchedulerDispatchFeedbackStore interface {
	RecordSchedulerDispatchOutcome(context.Context, executor.LeaseBinding, string) error
}

// SchedulerDispatchRelease receives the exact owner selected by the held writer.
type SchedulerDispatchRelease func(context.Context, Store, string, string) error

type SchedulerPoolRecoveryStore interface {
	RecoverSchedulerPoolRun(context.Context, string, func() time.Time, SchedulerDispatchRelease) error
}

// SchedulerDispatchPolicyStore evaluates policy under the existing selection
// writer; the supplied task is a read view, never mutation authority.
type SchedulerDispatchPolicyStore interface {
	WithSchedulerPolicy(context.Context, daemonproto.SchedulerDispatchSelection, func() time.Time, func(Store, *model.Task) error) error
}

// SchedulerTaskReadError identifies the task row read after authority and cursor
// validation. Missing policy evidence must never imply a missing task.
type SchedulerTaskReadError struct{ Err error }

func (e *SchedulerTaskReadError) Error() string { return e.Err.Error() }
func (e *SchedulerTaskReadError) Unwrap() error { return e.Err }
