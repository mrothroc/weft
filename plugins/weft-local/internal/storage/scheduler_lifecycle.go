package storage

import (
	"context"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// SchedulerLifecycleStore extends the existing dispatch ledger's authority
// owner. Callbacks receive its admitted transaction, never a caller proof.
type SchedulerLifecycleStore interface {
	ResolveSchedulerLease(context.Context, daemonproto.SchedulerLeaseParams, string, time.Duration, func() time.Time, func(Store) (daemonproto.WorkItem, error), func(Store, daemonproto.WorkItem) error) (daemonproto.SchedulerLeaseResult, error)
	PublishSchedulerLeasePayload(context.Context, daemonproto.SchedulerLeaseParams, daemonproto.SchedulerWorkLease, func() time.Time) (daemonproto.SchedulerLeaseResult, error)
	WithSchedulerDiagnostic(context.Context, daemonproto.SchedulerAcquisition, func() time.Time, func(Store) error) error
	RecoverSchedulerTask(context.Context, string, func() time.Time, func(Store) error) (bool, error)
	SchedulerRecoveryCandidates(context.Context, time.Time) ([]daemonproto.SchedulerAcquisition, error)
	SchedulerLifecycleContract(context.Context) (daemonproto.SchedulerLifecycleContractResult, error)
	GrantSchedulerAcquisition(context.Context, string, string, string, time.Duration, func() time.Time, func(Store) error) (daemonproto.SchedulerAcquisition, time.Time, error)
	ApplySchedulerLifecycle(context.Context, daemonproto.SchedulerLifecycleApplyParams, func() time.Time, func(Store, *daemonproto.SchedulerLifecycleReceipt) error) (daemonproto.SchedulerLifecycleApplyResult, error)
	UpdateSchedulerAcquisition(context.Context, daemonproto.SchedulerAcquisition, string, time.Duration, func() time.Time, func(Store) error) (time.Time, error)
}

// TaskLifecycleAdmissionStore admits the entire service operation before audit,
// counters, lifecycle CAS or append-only progress. It shares the ledger writer.
// A nil callback store preserves ordinary, never-scheduled service semantics;
// final storage predicates still exclude a concurrent first scheduler grant.
type TaskLifecycleAdmissionStore interface {
	WithTaskLifecycleAdmission(context.Context, string, string, func(Store) error) error
}
