package sqlite

// schema_migrations_v41_v42.go backfills pre-existing journey-less tasks onto
// their project's deterministic default "Backlog" journey (and epic).
//
// A task created before default-backlog resolution existed could be left with
// journey_id = NULL (a project-only create). Such a task exports without a
// journey and is dropped as `unsupported` on cloud migrate — a silent data-loss
// trap. Fixing new creates (service.TaskService.Create via EnsureDefaultBacklog)
// does not rescue tasks that already exist, so this migration attaches them to
// the same deterministic default hierarchy new creates now use.
//
// FROZEN BY DESIGN: this migration uses explicit, self-contained SQL against the
// v41 epics/user_journeys shape rather than reusing getEpic/ensureDefaultBacklog.
// A migration must not couple to helpers that evolve with the live schema — if a
// future version adds a column and updates getEpic's SELECT, reusing it here
// would issue a query for a column that does not exist at the v41 point in the
// chain. The stable id derivation and name/description constants ARE reused:
// they are versioned ("v1") and contractually frozen.
//
// Idempotent: the epic/journey are get-or-created by their deterministic ids and
// the UPDATE only touches rows that still lack a journey, so re-running is a
// no-op. Runs inside the per-step migration transaction (migrateSchema), so the
// whole backfill commits atomically or not at all.

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func migrateV41ToV42(tx *sql.Tx) error {
	ctx := context.Background()

	// Distinct projects that own at least one journey-less task. A task with no
	// project_id cannot be attached to a project's default hierarchy and is left
	// as-is (it is not the trap this migration addresses).
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT project_id FROM tasks
		 WHERE (journey_id IS NULL OR journey_id = '')
		   AND project_id IS NOT NULL AND project_id != ''`)
	if err != nil {
		return fmt.Errorf("v41->v42: listing projects with journey-less tasks: %w", err)
	}
	var projectIDs []string
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			_ = rows.Close()
			return fmt.Errorf("v41->v42: scanning project id: %w", err)
		}
		projectIDs = append(projectIDs, pid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("v41->v42: iterating projects: %w", err)
	}
	_ = rows.Close()

	now := formatTime(time.Now())
	for _, pid := range projectIDs {
		epicID := storage.DefaultBacklogEpicID(pid)
		journeyID := storage.DefaultBacklogJourneyID(pid)

		// Default epic (project child), epic BEFORE journey for the journey->epic
		// FK. ON CONFLICT(id) DO NOTHING makes create idempotent (re-runs and any
		// already-present default are no-ops).
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO epics (id, project_id, name, description, status, priority, due_date, acceptance_criteria, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO NOTHING`,
			epicID, pid, storage.DefaultBacklogName, storage.DefaultBacklogEpicDescription, "planned", 5, nil, "", now, now,
		); err != nil {
			return fmt.Errorf("v41->v42: creating default epic for project %s: %w", pid, err)
		}

		// Default journey (epic child).
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO user_journeys (id, epic_id, name, description, status, priority, due_date, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO NOTHING`,
			journeyID, epicID, storage.DefaultBacklogName, storage.DefaultBacklogJourneyDescription, "active", 5, nil, now, now,
		); err != nil {
			return fmt.Errorf("v41->v42: creating default journey for project %s: %w", pid, err)
		}

		// Attach journey-less tasks to the default journey. epic_id is set to the
		// default ONLY when the task has no direct epic — a task can be
		// journey-less yet carry a valid explicit epic_id (epic_id is an
		// independent link, and the create path preserves it), so overwriting it
		// unconditionally would destroy that association.
		if _, err := tx.ExecContext(ctx,
			`UPDATE tasks SET journey_id = ?, epic_id = COALESCE(NULLIF(epic_id, ''), ?)
			 WHERE (journey_id IS NULL OR journey_id = '') AND project_id = ?`,
			journeyID, epicID, pid,
		); err != nil {
			return fmt.Errorf("v41->v42: backfilling tasks for project %s: %w", pid, err)
		}
	}
	return nil
}
