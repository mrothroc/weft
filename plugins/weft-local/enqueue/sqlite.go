package enqueue

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// daemonEnqueueWorkerID is the workerID stamped on rows inserted by the
// enqueue path (not by a real worker). It matches the value previously
// hard-coded in internal/mcp/daemon_enqueue.go::NewLocalEnqueuer and is
// only used as a stable label for SQLiteTaskLeaser construction; the
// row's leased_by column is set by LeaseTask, not by Enqueue.
const daemonEnqueueWorkerID = "daemon-enqueue"

// SQLiteEnqueuer is the SQLite-backed implementation of
// mcp.LocalQueueEnqueuer. It wraps the plugin SQLiteTaskLeaser so that
// internal/mcp no longer needs a direct import on any SQLite package. Use
// NewSQLiteEnqueuer to construct one.
type SQLiteEnqueuer struct {
	leaser *sqlite.SQLiteTaskLeaser
}

// Compile-time guarantee that *SQLiteEnqueuer satisfies the neutral
// mcp.LocalQueueEnqueuer interface. If the interface signature changes
// and this adapter drifts, the build fails here rather than at a call
// site somewhere in the host.
var _ mcp.LocalQueueEnqueuer = (*SQLiteEnqueuer)(nil)

// NewSQLiteEnqueuer returns a SQLite-backed mcp.LocalQueueEnqueuer.
//
// db is the local task-queue database handle owned by the embedded
// SQLite storage plugin (see plugins/weft-local/embeddedstorage). The
// returned enqueuer is safe for concurrent use.
//
// Passing a nil db produces a non-nil enqueuer whose Enqueue method
// returns an explicit error on first use; this lets callers wire the
// enqueuer at startup without a nil-DB special case at every call site.
func NewSQLiteEnqueuer(db *sql.DB) *SQLiteEnqueuer {
	if db == nil {
		return &SQLiteEnqueuer{leaser: nil}
	}
	return &SQLiteEnqueuer{
		leaser: sqlite.NewSQLiteTaskLeaser(db, daemonEnqueueWorkerID, nil),
	}
}

// Enqueue translates the storage-neutral spec into the SQLite-side
// sqlite.QueueTask and delegates to the underlying SQLiteTaskLeaser.
// Priority is intentionally fixed at 0: the only caller path
// (mcp.LocalEnqueuer.SubmitTask) does not surface a priority on its
// public wire shape (see mcp.EnqueueRequest). When a future caller needs
// priority, add Priority to mcp.LocalQueueSpec and plumb it through here.
func (e *SQLiteEnqueuer) Enqueue(ctx context.Context, spec mcp.LocalQueueSpec) error {
	if e == nil || e.leaser == nil {
		return fmt.Errorf("sqlite enqueuer: not configured (nil database handle)")
	}
	// Storage-boundary backstop: an empty required engine is encoded into the
	// queue payload, where the worker reads it and fails as `engine "" not
	// registered`. Refuse before writing the row, so a caller that bypasses the
	// host's LocalEnqueuer validation still cannot persist an unrunnable row.
	if spec.RequiredEngine == "" {
		return fmt.Errorf("sqlite enqueuer: required engine is empty for task %s; refusing to enqueue an unrunnable row", spec.TaskID)
	}
	rawPayload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{
		TaskSpec:       json.RawMessage(spec.TaskSpec),
		RequiredEngine: spec.RequiredEngine,
		Contract:       spec.Contract,
		Workflow:       spec.Workflow,
	})
	if err != nil {
		return fmt.Errorf("sqlite enqueuer: marshal queue payload for task %s: %w", spec.TaskID, err)
	}
	return e.leaser.Enqueue(ctx, sqlite.QueueTaskRecord{
		TaskID:                   spec.TaskID,
		AdmissionKey:             spec.AdmissionKey,
		ExpectedDedupNamespaceID: spec.ExpectedDedupNamespaceID,
		Run:                      spec.Run,
		RawPayload:               rawPayload,
		Priority:                 0,
		ProjectRoot:              spec.ProjectRoot,
	})
}

// ValidateRunContract explicitly advertises the identity-aware queue implementation.
func (e *SQLiteEnqueuer) ValidateRunContract(context.Context) error {
	if e == nil || e.leaser == nil {
		return fmt.Errorf("local queue backend unavailable")
	}
	return nil
}

// ValidateExecutionContract attests to the versioned fields preserved by this
// queue adapter, served by the worker RunState and artifact bridges.
func (e *SQLiteEnqueuer) ValidateExecutionContract(_ context.Context, req dispatch.EnqueueRequest) error {
	if e == nil || e.leaser == nil {
		return dispatch.ValidatePoolExecutionSupport(req, 0, 0, 0)
	}
	return dispatch.ValidatePoolExecutionSupport(req, 1, 1, 1, 1)
}

// SubmissionDedupContract reuses the actual queue store identity without opening another store.
func (e *SQLiteEnqueuer) SubmissionDedupContract(ctx context.Context) (dispatch.SubmissionDedupAttestation, error) {
	if e == nil || e.leaser == nil {
		return dispatch.SubmissionDedupAttestation{}, fmt.Errorf("queue unavailable")
	}
	id, err := e.leaser.DedupNamespaceID(ctx)
	if err != nil {
		return dispatch.SubmissionDedupAttestation{}, err
	}
	return dispatch.SubmissionDedupAttestation{Contract: "same-key-same-digest-retained-v1", NamespaceID: id}, nil
}
