package storage

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

var (
	ErrProcessRecoveryOriginMismatch     = errors.New("process recovery origin mismatch")
	ErrProcessRecoveryOriginUnverifiable = errors.New("process recovery origin unverifiable")
	ErrProcessRecoveryReceiptNotFound    = errors.New("process recovery receipt not found")
	ErrProcessHoldNotFound               = errors.New("process hold not found")
	ErrProcessHoldFence                  = errors.New("process hold acquisition fence refused")
	ErrProcessHoldConflict               = errors.New("process hold identity or evidence conflict")
)

// ProcessHold is private provider custody, not a wire response or cleanup grant.
// Its lease and checkpoint data must never be logged or exposed to operators.
type ProcessHold struct {
	Recovery                 *public.ProcessRecoveryRecord `json:"-"`
	PendingCensusID          string                        `json:"-"`
	ReportDigest             string
	ID                       string
	Provider                 string
	WorkerID                 string
	Root                     string
	HostNamespace            string
	QueueID                  string
	TaskID                   string
	RunID                    string
	Attempt                  uint64
	ExecutionID              string
	Lease                    executor.LeaseRef
	SessionID                string
	WorkspaceID              string
	WorkspaceRoot            string
	MaterialRoot             string
	HeldAt                   time.Time
	ObservedAt               *time.Time
	Drain                    public.ProcessDrain
	RetainedCheckpointJSON   json.RawMessage
	RetainedCheckpointDigest string
	CheckpointState          string
	Revision                 uint64                          `json:"-"`
	CapacityState            string                          `json:"-"`
	MaterialState            string                          `json:"-"`
	RetirementGeneration     string                          `json:"-"`
	Release                  *public.WorkerReleaseHoldResult `json:"-"`
}

// String prevents incidental error/diagnostic formatting from exposing custody.
func (ProcessHold) String() string { return "private process hold" }

// ProcessHoldReader is an optional port; hold reads grant no execution authority.
type ProcessHoldReader interface {
	GetProcessHold(context.Context, string) (*ProcessHold, error)
	ListProcessHolds(context.Context) ([]ProcessHold, error)
}

// ProcessHoldWriter is available only on an existing transaction-scoped store.
// The caller must supply the captured execution binding; no release is provided.
type ProcessHoldWriter interface {
	PreserveProcessHold(context.Context, ProcessHold) (ProcessHold, error)
}

// ProcessHoldReportReplay authenticates an exact retained terminal receipt. It
// never authorizes execution, cleanup, a changed report or hold retirement.
// Like the writer, this port exists only inside the native transaction.
type ProcessHoldReportReplay interface {
	ReplayProcessHoldReport(context.Context, executor.LeaseBinding, string, string, string) (bool, error)
}

// ProcessHoldReleaser exists only on the native reserved writer. The provider
// authenticates actor from its process credentials before invoking this port.
// Callback is the existing audited claim-release policy, not a dispatch hook.
type ProcessHoldReleaser interface {
	ReleaseProcessHold(context.Context, public.WorkerReleaseHoldParams, string, func() time.Time, SchedulerDispatchRelease) (public.WorkerReleaseHoldResult, error)
}

// ProcessWorkspaceRefusal renders no path, evidence or arbitrary storage cause.
type ProcessWorkspaceRefusal struct{ Err error }

func (e *ProcessWorkspaceRefusal) Error() string {
	return "persistent workspace is retained by an unproven process hold"
}
func (e *ProcessWorkspaceRefusal) Unwrap() error { return e.Err }

// Equal compares custody field by field, using instant equality for timestamps.
// Structural equality would compare monotonic readings and Location pointers.
func (h ProcessHold) Equal(o ProcessHold) bool {
	return h.ReportDigest == o.ReportDigest &&
		h.ID == o.ID &&
		h.Provider == o.Provider &&
		h.WorkerID == o.WorkerID &&
		h.Root == o.Root &&
		h.HostNamespace == o.HostNamespace &&
		h.QueueID == o.QueueID &&
		h.TaskID == o.TaskID &&
		h.RunID == o.RunID &&
		h.Attempt == o.Attempt &&
		h.ExecutionID == o.ExecutionID &&
		h.Lease.Token == o.Lease.Token &&
		h.Lease.Generation == o.Lease.Generation &&
		h.SessionID == o.SessionID &&
		h.WorkspaceID == o.WorkspaceID &&
		h.WorkspaceRoot == o.WorkspaceRoot &&
		h.MaterialRoot == o.MaterialRoot &&
		h.HeldAt.Equal(o.HeldAt) &&
		processHoldTimeEqual(h.ObservedAt, o.ObservedAt) &&
		reflect.DeepEqual(h.Drain, o.Drain) &&
		reflect.DeepEqual(h.RetainedCheckpointJSON, o.RetainedCheckpointJSON) &&
		h.RetainedCheckpointDigest == o.RetainedCheckpointDigest &&
		h.CheckpointState == o.CheckpointState &&
		h.Revision == o.Revision &&
		h.CapacityState == o.CapacityState &&
		h.MaterialState == o.MaterialState &&
		h.RetirementGeneration == o.RetirementGeneration &&
		processHoldReleaseEqual(h.Release, o.Release)
}
func processHoldTimeEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}
func processHoldReleaseEqual(a, b *public.WorkerReleaseHoldResult) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	left, right := *a, *b
	if !left.Audit.RecordedAt.Equal(right.Audit.RecordedAt) || !left.Audit.Snapshot.CapturedAt.Equal(right.Audit.Snapshot.CapturedAt) || !processHoldTimeEqual(left.Audit.Snapshot.RetainedObservedAt, right.Audit.Snapshot.RetainedObservedAt) {
		return false
	}
	left.Audit.RecordedAt = right.Audit.RecordedAt
	left.Audit.Snapshot.CapturedAt = right.Audit.Snapshot.CapturedAt
	left.Audit.Snapshot.RetainedObservedAt = right.Audit.Snapshot.RetainedObservedAt
	return reflect.DeepEqual(left, right)
}
