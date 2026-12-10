package storage

import (
	"context"
	"time"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// ProcessRecoveryWriter is scoped to the provider's native writer transaction.
type ProcessRecoveryWriter interface {
	RecordProcessLaunch(context.Context, public.WorkerProcessRecordParams, string, string, string, time.Time) (public.WorkerProcessRecordResult, error)
	ApplyProcessRecovery(context.Context, public.WorkerProcessRecoveryApplyParams, string, func() time.Time, SchedulerDispatchRelease) (public.WorkerProcessRecoveryApplyResult, error)
}
