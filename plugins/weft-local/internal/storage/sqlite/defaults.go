package sqlite

import (
	"context"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ensureDefaultBacklog resolves-or-creates the project's deterministic default
// "Backlog" epic and journey on the given querier, epic BEFORE journey (the
// user_journeys.epic_id FK requires the epic row to exist first). It is
// idempotent AND race-safe: each row is written with INSERT ... ON CONFLICT(id)
// DO NOTHING, so a row that already exists is left untouched and two concurrent
// first-use callers — even from separate processes on the same .weft/sdlc.db —
// converge on the same deterministic ids instead of one failing on a primary-key
// clash. ON CONFLICT only swallows the PK conflict; an FK violation (e.g. the
// project does not exist) still surfaces.
//
// Callers run it inside a transaction (see SQLiteStore.EnsureDefaultBacklog and
// txStore.EnsureDefaultBacklog) so the pair is created atomically. Mirrors the
// hosted provider's EnsureDefaultJourney:
// same resolve-or-create-pair shape, adapted to weft-local's native ids and
// status vocabulary (epic "planned", journey "active" — createEpic/createJourney
// defaults — rather than cloud's "active"/"active").
func ensureDefaultBacklog(ctx context.Context, q querier, projectID string) (storage.DefaultBacklogResult, error) {
	if projectID == "" {
		return storage.DefaultBacklogResult{}, fmt.Errorf("project_id is required: %w", model.ErrInvalid)
	}
	epicID := storage.DefaultBacklogEpicID(projectID)
	journeyID := storage.DefaultBacklogJourneyID(projectID)
	now := formatTime(time.Now())

	// Default epic (project child), epic BEFORE journey for the journey->epic FK.
	// A missing project trips the epics.project_id FK (not a PK conflict, so
	// ON CONFLICT does not swallow it), surfaced as model.ErrNotFound.
	if _, err := q.ExecContext(ctx,
		`INSERT INTO epics (id, project_id, name, description, status, priority, due_date, acceptance_criteria, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO NOTHING`,
		epicID, projectID, storage.DefaultBacklogName, storage.DefaultBacklogEpicDescription, "planned", 5, nil, "", now, now,
	); err != nil {
		if isFKConstraintError(err) {
			return storage.DefaultBacklogResult{}, fmt.Errorf("project %s: %w", projectID, model.ErrNotFound)
		}
		return storage.DefaultBacklogResult{}, fmt.Errorf("creating default epic: %w", err)
	}

	// Default journey (epic child). The epic is guaranteed to exist now.
	if _, err := q.ExecContext(ctx,
		`INSERT INTO user_journeys (id, epic_id, name, description, status, priority, due_date, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO NOTHING`,
		journeyID, epicID, storage.DefaultBacklogName, storage.DefaultBacklogJourneyDescription, "active", 5, nil, now, now,
	); err != nil {
		return storage.DefaultBacklogResult{}, fmt.Errorf("creating default journey: %w", err)
	}

	return storage.DefaultBacklogResult{EpicID: epicID, JourneyID: journeyID}, nil
}

// EnsureDefaultBacklog resolves-or-creates the project's default Backlog
// epic+journey in its own transaction.
func (s *SQLiteStore) EnsureDefaultBacklog(ctx context.Context, projectID string) (storage.DefaultBacklogResult, error) {
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return storage.DefaultBacklogResult{}, fmt.Errorf("begin default-backlog tx: %w", err)
	}
	res, err := ensureDefaultBacklog(ctx, tx, projectID)
	if err != nil {
		_ = tx.Rollback()
		return storage.DefaultBacklogResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return storage.DefaultBacklogResult{}, fmt.Errorf("commit default-backlog tx: %w", err)
	}
	return res, nil
}

// EnsureDefaultBacklog participates in the caller's transaction rather than
// opening a nested one.
func (t *txStore) EnsureDefaultBacklog(ctx context.Context, projectID string) (storage.DefaultBacklogResult, error) {
	return ensureDefaultBacklog(ctx, t.tx, projectID)
}
