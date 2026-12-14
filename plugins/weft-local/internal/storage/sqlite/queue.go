package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const defaultQueueLeaseDuration = 5 * time.Minute

// leaseRefusedReasonNotInWorkState is the structured reason code emitted when a
// queue row is refused because its task is no longer in a work state.
const leaseRefusedReasonNotInWorkState = "lease_refused_task_not_in_work_state"

// workStateAllowlist is the set of task statuses for which a queue row may be
// leased. It is an ALLOWLIST that fails CLOSED: a status not named here —
// including a value this binary does not recognise — is never leased, because
// its payload belongs to work the task is no longer in. `escalated` is the
// defect case: its rows must not be re-issued after a lease expiry, because the
// escalation re-run guarantee depends on it. `in_progress` must STAY here: an
// expired lease on an in-progress task is ordinary worker-crash recovery, not
// abandoned work.
var workStateAllowlist = []model.TaskStatus{
	model.TaskStatusTodo,
	model.TaskStatusClaimed,
	model.TaskStatusInProgress,
	model.TaskStatusNeedsDesign,
	model.TaskStatusDesignReady,
	model.TaskStatusReadyForImplementation,
}

// blockedStateSkipList names statuses whose rows are neither leased nor
// terminalized: the one exception carved out of "refuse".
//
// `blocked` is a MERELY PAUSED state, not an ended one. A task can be enqueued
// at todo, blocked before its first lease, and later unblocked through an
// ordinary status transition — which does not re-enqueue. Terminalizing the row
// in that window would strand the work: nothing would ever hand it out again.
// So a blocked task's row stays PENDING and the lease predicate simply skips it;
// once the task returns to a work state the same row is leased exactly once.
//
// Every other status outside workStateAllowlist — including escalated and any
// unrecognised value — is still refused AND terminalized, so the set of rows
// this defence fails closed stays as wide as it was.
var blockedStateSkipList = []model.TaskStatus{
	model.TaskStatusBlocked,
}

const (
	queueStatusPending   = "pending"
	queueStatusLeased    = "leased"
	queueStatusCompleted = "completed"
	queueStatusFailed    = "failed"
)

var (
	ErrQueueEmpty         = errors.New("no tasks available")
	ErrQueueLeaseExpired  = errors.New("lease expired")
	ErrQueueLeaseNotFound = errors.New("lease not found")
)

// QueueTaskRecord is the opaque serialized payload stored in task_queue for
// local workers.
type QueueTaskRecord struct {
	ExpectedDedupNamespaceID string

	AdmissionKey string
	Run          executor.RunAdmission
	TaskID       string
	RawPayload   json.RawMessage
	Priority     int

	// ProjectRoot is the expected worktree the task must execute in. When
	// non-empty, LeaseTask only hands the row to a SQLiteTaskLeaser whose
	// own projectRoot matches. Empty means "unscoped" — any worker may
	// lease the row (preserves legacy behavior for ad-hoc enqueues).
	//
	// This pairs with the daemon's project_root pin file
	// (.weft/worker_project_root); together they make local dispatch
	// repo-aware and prevent a cross-repo leak where a worker
	// bound to repo A executed a task targeting repo B.
	ProjectRoot string
}

// QueueLeaseRecord is the opaque queue row claimed by a worker.
type QueueLeaseRecord struct {
	ProcessDrainVersion int
	ProcessHost         daemonproto.ProcessHostIdentity
	// Run is the row-authoritative identity bound to this authenticated grant.
	Run        executor.RunBinding
	RowID      string
	LeaseToken string
	// LeaseGeneration fences RowID independently of the legacy task-token adapter.
	LeaseGeneration string
	TaskID          string
	RawPayload      json.RawMessage
	LeaseTimeout    time.Duration
}

// SQLiteTaskLeaser leases queued tasks from the local SQLite task queue.
//
// When projectRoot is non-empty, LeaseTask only returns rows whose own
// project_root column is empty (unscoped, legacy) or equal to the worker's
// projectRoot. This is the routing filter that prevents cross-repo leases
// in local mode — the daemon advertises a pinned project_root at startup
// (see internal/cli/daemon_worker.go::pinWorkerProjectRoot), and that pin
// flows into NewSQLiteTaskLeaserWithProjectRoot.
type SQLiteTaskLeaser struct {
	continuation                 bool
	processDrainProvider         string
	processDrainMaxParallel      int
	processWorkspaceProfile      string
	externalEffectWorkspaceKind  string
	externalEffectRuntimeLocator string
	effectRecoveryHost           func(context.Context) (daemonproto.ProcessHostIdentity, error)
	boundAdmissionContract       bool
	db                           *sql.DB
	workerID                     string
	projectRoot                  string // Original registration and receipt identity.
	queueRoot                    string // Canonical routing scope fixed at registration.
	engines                      []string
	emptyEnginesLog              sync.Once
	parserDivergenceLog          sync.Once
	leaseDuration                time.Duration
	now                          func() time.Time

	// logger receives the structured refusal line when a row is reaped because
	// its task left the work states. Defaults to slog.Default().
	logger *slog.Logger

	mu         sync.Mutex
	activeRows map[string]string
}

// NewSQLiteTaskLeaser creates a local SQLite-backed task leaser with no
// project_root routing. Equivalent to NewSQLiteTaskLeaserWithProjectRoot
// with an empty root. Only registered engines are eligible. Nil engines
// permit enqueue but cannot acquire work. Used by ad-hoc enqueue paths (daemon-enqueue)
// where the caller doesn't represent a real worker.
func NewSQLiteTaskLeaser(db *sql.DB, workerID string, engines []string) *SQLiteTaskLeaser {
	return NewSQLiteTaskLeaserWithProjectRoot(db, workerID, "", engines)
}

// NewSQLiteTaskLeaserWithProjectRoot creates a local SQLite-backed task
// leaser bound to a specific worker project_root. LeaseTask filters
// pending rows so the worker only leases tasks targeting its own root
// (or unscoped tasks). Tasks targeting a different root remain pending
// for a worker bound to the matching root. Only the supplied engine names
// may acquire work; an empty engine set admits no rows.
func NewSQLiteTaskLeaserWithProjectRoot(db *sql.DB, workerID, projectRoot string, engines []string) *SQLiteTaskLeaser {
	return &SQLiteTaskLeaser{
		db:            db,
		workerID:      workerID,
		engines:       storage.NormalizeLeaseEngines(engines),
		projectRoot:   projectRoot,
		queueRoot:     storage.CanonicalQueueRoot(projectRoot),
		leaseDuration: defaultQueueLeaseDuration,
		now:           func() time.Time { return time.Now().UTC() },
		logger:        slog.Default(),
		activeRows:    make(map[string]string),
	}
}

// ProjectRoot returns the worker project_root this leaser is bound to. Empty
// means "no root routing filter applied"; engine matching still applies.
func (l *SQLiteTaskLeaser) ProjectRoot() string {
	return l.projectRoot
}

// Enqueue inserts a new row into the local task queue.
func (l *SQLiteTaskLeaser) Enqueue(ctx context.Context, task QueueTaskRecord) error {
	err := l.enqueueAdmission(ctx, task)
	// database/sql can finish its cancellation rollback before Commit observes
	// expiry. Preserve the deadline sentinel without hiding unrelated SQL errors.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && (errors.Is(err, sql.ErrTxDone) || errors.Is(err, context.Canceled)) {
		return errors.Join(context.DeadlineExceeded, err)
	}
	return err
}

// LeaseTask claims the next available pending task or reclaims an expired lease.
//
// When the leaser was constructed with a non-empty projectRoot, the
// candidate row's own project_root column must be empty (unscoped) or
// match the leaser's projectRoot. Tasks targeting a different root are
// left pending so a worker bound to that root can pick them up — the
// repo-aware routing invariant. When projectRoot is empty, every pending
// row is a candidate (preserves legacy behavior for ad-hoc enqueues).
func (l *SQLiteTaskLeaser) LeaseTask(ctx context.Context) (*QueueLeaseRecord, error) {
	return l.acquirePrepared(ctx, nil, nil)
}

// UpdateStatus marks an actively leased queue row as completed or failed.
func (l *SQLiteTaskLeaser) UpdateStatus(ctx context.Context, leaseToken, status string) error {
	if status != queueStatusCompleted && status != queueStatusFailed {
		return fmt.Errorf("update queue status %q: unsupported status", status)
	}

	l.mu.Lock()
	generationText, ok := l.activeRows[leaseToken]
	l.mu.Unlock()
	ref := executor.LeaseRef{Token: leaseToken, Generation: generationText}
	if binding, bound := executor.LeaseBindingFromContext(ctx); bound {
		if binding.Lease.Token != leaseToken {
			return ErrQueueLeaseNotFound
		}
		ref = binding.Lease
	}
	generation, err := parseLeaseGeneration(ref)
	if err != nil {
		return ErrQueueLeaseNotFound
	}
	predicate, args := boundLeaseAuthorityPredicate(ctx, ref, generation, l.workerID, l.queueRoot, l.mutationNow(ctx))
	query := `UPDATE task_queue
		 SET status = ?, terminal_at = datetime('now'), lease_expires_at = NULL
		 WHERE ` + predicate
	args = append([]any{status}, args...)

	res, err := l.mutationSQL(ctx).ExecContext(ctx, query, args...)
	if err != nil {
		// The row may still be ours; keep tracking it so a retry can target it.
		return fmt.Errorf("update queue status: %w", err)
	}

	// A successful statement is not yet a committed terminal outcome. The
	// owning transaction publishes removal, including its zero-row case.
	forget := func() {
		l.mu.Lock()
		if l.activeRows[leaseToken] == ref.Generation {
			delete(l.activeRows, leaseToken)
		}
		l.mu.Unlock()
	}
	if scope, ambient := ctx.Value(leaseTransactionKey{}).(leaseTransaction); ambient && scope.store != nil {
		scope.store.postCommit = append(scope.store.postCommit, forget)
	} else {
		forget()
	}

	// Zero rows means the lease row is gone: it expired or was terminalized
	// (row known), or was never tracked by this leaser.
	zeroErr := error(ErrQueueLeaseNotFound)
	if ok {
		zeroErr = ErrQueueLeaseExpired
	}
	return requireRowsAffected(res,
		"update queue status: rows affected",
		zeroErr,
	)
}

// PendingMismatchedProjectRoots returns the count of pending task_queue rows
// whose project_root is non-empty and does NOT match the leaser's projectRoot.
// Surfaces drift to operator-facing tooling: when this number is non-zero, the
// daemon is leaving repo-scoped tasks unleased because no matching worker has
// claimed them yet. Returns 0 when the leaser has no projectRoot bound.
func (l *SQLiteTaskLeaser) PendingMismatchedProjectRoots(ctx context.Context) (int, error) {
	scope, args := leaseRootAdmission(l.queueRoot)
	if scope == "" {
		return 0, nil
	}
	var count int
	if err := l.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM task_queue WHERE status = ? AND NOT `+scope,
		append([]any{queueStatusPending}, args...)...,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("count pending mismatched project_root: %w", err)
	}
	return count, nil
}
