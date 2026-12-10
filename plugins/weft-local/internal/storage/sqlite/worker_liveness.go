package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

// ErrWorkerLivenessNotFound is returned by ReadWorkerLiveness when no row has
// been recorded for the requested project root. It is a distinct sentinel so a
// caller cannot mistake an absent pulse for a pulse at the zero time — the two
// mean opposite things to a dispatch-consumer liveness check (unknown vs. long
// dead), and the host must fail closed on "unknown".
var ErrWorkerLivenessNotFound = errors.New("no worker liveness recorded for project")

// WorkerLivenessRecord is the per-project pulse written by whichever worker
// daemon currently serves a project root. One row per project root: the row is
// updated in place (see UpsertWorkerLiveness), so a worker that stops leaves a
// stale last_seen rather than a second, permanently-live row.
type WorkerLivenessRecord struct {
	ProjectRoot string
	WorkerID    string
	LastSeen    time.Time
	UpdatedAt   time.Time
}

// workerLivenessSchemaDDL is the single source of truth for the worker_liveness
// table, shared by the fresh-schema constant (via schema.go) and the frozen
// v47->v48 migration, exactly as workspaceSchemaDDL is shared with
// migrateV45ToV46. Keeping one const means the fresh and migrated shapes cannot
// drift — which TestMigration_V47ToV48_CreatesWorkerLiveness asserts column for
// column.
//
// project_root is the PRIMARY KEY (not (project_root, worker_id)): the reader
// asks "is anything draining this project?", so the row must be per project and
// must not go stale under a worker_id that has since been replaced.
const workerLivenessSchemaDDL = `
CREATE TABLE IF NOT EXISTS worker_liveness (
    project_root TEXT PRIMARY KEY,
    worker_id    TEXT NOT NULL,
    last_seen    TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);
`

// RecordWorkerPulse writes a pulse through a raw handle (the capability-surface
// entry point). The caller's handle is already schema-migrated: sqlite.New runs
// initSchema, which applies the v47->v48 step, so this is a single upsert.
func RecordWorkerPulse(ctx context.Context, db *sql.DB, rec WorkerLivenessRecord) error {
	return upsertWorkerLiveness(ctx, db, rec)
}

// ReadWorkerPulse reads a pulse through a raw handle, returning
// ErrWorkerLivenessNotFound when no row exists for the project root.
func ReadWorkerPulse(ctx context.Context, db *sql.DB, projectRoot string) (WorkerLivenessRecord, error) {
	return readWorkerLiveness(ctx, db, projectRoot)
}

// DeleteWorkerPulse clears a pulse through a raw handle, keyed by BOTH the
// project root and the worker id. This is the deregistration path a clean worker
// shutdown takes.
//
// The worker id is part of the key even though project_root alone is the PRIMARY
// KEY: a worker that is stopping must not erase the pulse of a DIFFERENT worker
// that has since taken the project over, because that row is a live consumer.
// A missing row is not an error — deregistration is idempotent.
func DeleteWorkerPulse(ctx context.Context, db *sql.DB, projectRoot, workerID string) error {
	return deleteWorkerLiveness(ctx, db, projectRoot, workerID)
}

// upsertWorkerLiveness writes (or refreshes) the pulse row for the record's
// project root. It follows the package's single-statement ON CONFLICT upsert
// idiom (see getOrCreateAgent in agents.go) rather than SELECT-then-INSERT, so
// two worker daemons racing on the same project cannot both insert.
func upsertWorkerLiveness(ctx context.Context, q querier, rec WorkerLivenessRecord) error {
	if rec.ProjectRoot == "" {
		return errors.New("worker liveness project root: must not be empty")
	}
	if rec.WorkerID == "" {
		return errors.New("worker liveness worker id: must not be empty")
	}
	now := time.Now()
	if rec.LastSeen.IsZero() {
		rec.LastSeen = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}

	_, err := q.ExecContext(ctx,
		`INSERT INTO worker_liveness (project_root, worker_id, last_seen, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(project_root) DO UPDATE SET
		     worker_id  = excluded.worker_id,
		     last_seen  = excluded.last_seen,
		     updated_at = excluded.updated_at`,
		rec.ProjectRoot, rec.WorkerID, formatTime(rec.LastSeen), formatTime(rec.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("upserting worker liveness for %s: %w", rec.ProjectRoot, err)
	}
	return nil
}

// readWorkerLiveness returns the pulse row for the project root, or
// ErrWorkerLivenessNotFound when none has been recorded.
func readWorkerLiveness(ctx context.Context, q querier, projectRoot string) (WorkerLivenessRecord, error) {
	if projectRoot == "" {
		return WorkerLivenessRecord{}, errors.New("worker liveness project root: must not be empty")
	}
	row := q.QueryRowContext(ctx,
		`SELECT project_root, worker_id, last_seen, updated_at FROM worker_liveness WHERE project_root = ?`,
		projectRoot,
	)

	var (
		rec            WorkerLivenessRecord
		lastSeen, upAt string
	)
	if err := row.Scan(&rec.ProjectRoot, &rec.WorkerID, &lastSeen, &upAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return WorkerLivenessRecord{}, fmt.Errorf("worker liveness for %s: %w", projectRoot, ErrWorkerLivenessNotFound)
		}
		return WorkerLivenessRecord{}, fmt.Errorf("reading worker liveness for %s: %w", projectRoot, err)
	}

	parsed, err := timefmt.Parse(lastSeen)
	if err != nil {
		return WorkerLivenessRecord{}, fmt.Errorf("parsing worker liveness last_seen for %s: %w", projectRoot, err)
	}
	parsedUpd, err := timefmt.Parse(upAt)
	if err != nil {
		return WorkerLivenessRecord{}, fmt.Errorf("parsing worker liveness updated_at for %s: %w", projectRoot, err)
	}
	rec.LastSeen = parsed
	rec.UpdatedAt = parsedUpd
	return rec, nil
}

// deleteWorkerLiveness removes the pulse row matching BOTH the project root and
// the worker id. Deleting nothing (absent row, or a row owned by a different
// worker) is not an error: the caller is shutting down and must not fail over
// bookkeeping, and a redundant delete is harmless.
func deleteWorkerLiveness(ctx context.Context, q querier, projectRoot, workerID string) error {
	if projectRoot == "" {
		return errors.New("worker liveness project root: must not be empty")
	}
	if workerID == "" {
		return errors.New("worker liveness worker id: must not be empty")
	}
	_, err := q.ExecContext(ctx,
		`DELETE FROM worker_liveness WHERE project_root = ? AND worker_id = ?`,
		projectRoot, workerID,
	)
	if err != nil {
		return fmt.Errorf("deleting worker liveness for %s: %w", projectRoot, err)
	}
	return nil
}

// UpsertWorkerLiveness records a pulse. Unlike audit entities, liveness is not
// exported: it is ephemeral runtime state rewritten on every heartbeat, like the
// task queue, and exporting it would churn the export on a 30s cadence.
func (s *SQLiteStore) UpsertWorkerLiveness(ctx context.Context, rec WorkerLivenessRecord) error {
	return upsertWorkerLiveness(ctx, s.db, rec)
}

func (s *SQLiteStore) ReadWorkerLiveness(ctx context.Context, projectRoot string) (WorkerLivenessRecord, error) {
	return readWorkerLiveness(ctx, s.db, projectRoot)
}

func (s *SQLiteStore) DeleteWorkerLiveness(ctx context.Context, projectRoot, workerID string) error {
	return deleteWorkerLiveness(ctx, s.db, projectRoot, workerID)
}

func (t *txStore) UpsertWorkerLiveness(ctx context.Context, rec WorkerLivenessRecord) error {
	return upsertWorkerLiveness(ctx, t.tx, rec)
}

func (t *txStore) ReadWorkerLiveness(ctx context.Context, projectRoot string) (WorkerLivenessRecord, error) {
	return readWorkerLiveness(ctx, t.tx, projectRoot)
}

func (t *txStore) DeleteWorkerLiveness(ctx context.Context, projectRoot, workerID string) error {
	return deleteWorkerLiveness(ctx, t.tx, projectRoot, workerID)
}
