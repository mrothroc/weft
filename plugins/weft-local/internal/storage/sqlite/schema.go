package sqlite

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// SchemaVersionMismatchError is returned when the database schema version
// cannot be opened by this binary in the requested mode.
type SchemaVersionMismatchError struct {
	Have int
	Want int
}

// IncompatibleDatabaseError is returned when an existing database stamps a
// recognized schema_version but its actual table shape does not match this
// weft lineage — e.g. a database created by an older/foreign weft (the old
// monolith) whose task_status_log carries old_status/new_status instead of
// from_status/to_status, yet whose _weft_meta.schema_version collides with the
// current SchemaVersion.
//
// This is surfaced BEFORE any mutating lifecycle repair runs, so the operator
// gets a clear, actionable message naming the database file instead of a raw
// SQLite "no column named from_status" error thrown deep inside the repair
// audit. The check is positive: it requires the columns this lineage writes to
// be present; Detail enriches the diagnostic when the foreign columns are seen.
type IncompatibleDatabaseError struct {
	// Path is the on-disk path of the incompatible database.
	Path string
	// Detail is an optional human-readable note about what diverged (e.g.
	// which expected columns are missing / which foreign columns were found).
	Detail string
}

func (e *IncompatibleDatabaseError) Error() string {
	msg := fmt.Sprintf(
		"incompatible local database %q: it was created by an older or incompatible weft; "+
			"move it aside (e.g. rename it) or export it with the old weft and reimport",
		e.Path,
	)
	if e.Detail != "" {
		msg += " [" + e.Detail + "]"
	}
	return msg
}

// SchemaVersion is the expected database schema version.
// If the database has a different version, the binary attempts known
// in-place migrations and otherwise refuses to start.
//
// This is the canonical SDLC schema version. Plugin absorbs
// host's work-session migrations (formerly host v31->v32 / v32->v33) into
// plugin chronology so a host-stamped v33 DB upgrades cleanly to the
// current plugin version. See the v9.1 storage drift-audit
// (section 5 item M1) for the full migration-renumbering rationale.
const SchemaVersion = worktreeClearanceSchemaVersion

var (
	releaseStatusDefaultSQL = quoteSQLString(string(model.ReleaseStatusPlanned))
	releaseStatusCheckSQL   = quoteSQLStrings(model.ReleaseStatuses())
	designStatusDefaultSQL  = quoteSQLString(string(model.DesignStatusDraft))
	designStatusCheckSQL    = quoteSQLStrings(model.DesignStatuses())
)

const currentTaskTableDefinition = `(
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    epic_id         TEXT REFERENCES epics(id) ON DELETE SET NULL,
    journey_id      TEXT REFERENCES user_journeys(id) ON DELETE SET NULL,
    release_id      TEXT REFERENCES releases(id) ON DELETE SET NULL,
    title           TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    acceptance_criteria TEXT NOT NULL DEFAULT '',
    -- status no longer carries a closed CHECK enum. Validation lives in Go via
    -- model.IsTaskStatus + the per-project process state machine, which are
    -- regenerated from the canonical sdlc-contract/workflows/software-engineering.yaml.
    -- Matches the deliberate host omission at internal/storage/sqlite/schema.go.
    status          TEXT NOT NULL DEFAULT 'todo',
    priority        TEXT NOT NULL DEFAULT 'medium'
                    CHECK(priority IN ('critical','high','medium','low')),
    assigned_to     TEXT NOT NULL DEFAULT '',
    claimed_by      TEXT NOT NULL DEFAULT '',
    claimed_at      TEXT,
    -- worker-runtime completion lock; empty = unlocked.
    locked_by       TEXT NOT NULL DEFAULT '',
    estimated_hours REAL NOT NULL DEFAULT 0
                    CHECK(estimated_hours >= 0),
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    completed_at    TEXT,
    ` + taskWSJFDefinitions + `,
    CHECK(status != 'claimed' OR (trim(claimed_by) != '' AND claimed_at IS NOT NULL)),
    CHECK(status != 'in_progress' OR trim(claimed_by) != ''),
    CHECK(status != 'completed' OR (completed_at IS NOT NULL AND trim(claimed_by) = '' AND claimed_at IS NULL))
)`

// schema contains the complete DDL for a fresh database at SchemaVersion.
var schema = fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS task_completion_locks (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 locker_id TEXT NOT NULL,
 queue_id TEXT NOT NULL,
 lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
 lease_root TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS _weft_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS interchange_imports (
    envelope_sha256 TEXT PRIMARY KEY,
    format_version  TEXT NOT NULL,
    imported_count  INTEGER NOT NULL CHECK(imported_count >= 0),
    counts_json     TEXT NOT NULL,
    source_map_json TEXT NOT NULL,
    created_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS projects (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','archived')),
    priority     TEXT NOT NULL DEFAULT 'medium'
                 CHECK(priority IN ('critical','high','medium','low')),
    -- per-project workflow process name. Empty string is the sentinel for
    -- "use the global default process" — resolver (internal/process.ProcessResolver)
    -- interprets it via process.FallbackProcessName. No CHECK constraint: process
    -- names are user-defined (bundled + custom YAML); resolver owns validation.
    -- Mirrors the host's v20->v21 column (internal/storage/sqlite/schema.go).
    process_name TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS releases (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT %s
                CHECK(status IN (%s)),
    reviewed_at TEXT,
    labels      TEXT NOT NULL DEFAULT '',
    source_sha  TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    UNIQUE(project_id, name)
);

CREATE TABLE IF NOT EXISTS epics (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'planned'
                        CHECK(status IN ('active','completed','cancelled','on_hold','planned')),
    priority            INTEGER NOT NULL DEFAULT 5 CHECK(priority BETWEEN 1 AND 10),
    due_date            TEXT,
    acceptance_criteria TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS user_journeys (
    id          TEXT PRIMARY KEY,
    epic_id     TEXT REFERENCES epics(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'active'
                CHECK(status IN ('active','completed','cancelled','on_hold')),
    priority    INTEGER NOT NULL DEFAULT 5 CHECK(priority BETWEEN 1 AND 10),
    due_date    TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks `+currentTaskTableDefinition+`;

CREATE INDEX IF NOT EXISTS idx_tasks_project_id ON tasks(project_id);
CREATE INDEX IF NOT EXISTS idx_epics_project_id ON epics(project_id);
CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id);
CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id);

CREATE TABLE IF NOT EXISTS task_progress (
    id         TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    percentage INTEGER NOT NULL CHECK(percentage BETWEEN 0 AND 100),
    notes      TEXT NOT NULL DEFAULT '',
    logged_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_task_progress_task ON task_progress(task_id);

CREATE TABLE IF NOT EXISTS task_status_log (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    from_status TEXT NOT NULL,
    to_status   TEXT NOT NULL,
    changed_by  TEXT NOT NULL,
    changed_at  TEXT NOT NULL,
    reason      TEXT NOT NULL DEFAULT '',
    lifecycle_seq INTEGER,
    action_audit TEXT
);

`+taskLifecycleHistoryIndex+`;
CREATE INDEX IF NOT EXISTS idx_task_status_log_task ON task_status_log(task_id);

CREATE TABLE IF NOT EXISTS task_queue (
    id               TEXT PRIMARY KEY,
    task_id          TEXT NOT NULL,
    task_spec        BLOB NOT NULL,
    status           TEXT NOT NULL DEFAULT 'pending'
                     CHECK(status IN ('pending', 'leased', 'completed', 'failed')),
    priority         INTEGER NOT NULL DEFAULT 0,
    leased_at        DATETIME,
    leased_by        TEXT,
    lease_expires_at DATETIME,
    project_root     TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    -- appended by v49->v50, before the generation added by v52->v53, so the
    -- fresh column order matches the historical ALTER TABLE ADD COLUMN order.
    terminal_at      DATETIME,
    lease_generation INTEGER NOT NULL DEFAULT 0
                     CHECK(typeof(lease_generation) = 'integer' AND lease_generation >= 0),
    admission_key TEXT,
    admission_digest TEXT,
    run_id TEXT,
    dispatched_at TEXT,
    placement TEXT,
    predecessor_run_id TEXT,
    run_attempt INTEGER CHECK(run_attempt IS NULL OR (typeof(run_attempt)='integer' AND run_attempt>=0)),
    grant_run_contract_version INTEGER CHECK(grant_run_contract_version IS NULL OR grant_run_contract_version IN (1,2)),
    process_drain_hold_required INTEGER NOT NULL DEFAULT 0 CHECK(process_drain_hold_required IN (0,1))
);

CREATE INDEX IF NOT EXISTS idx_task_queue_status
    ON task_queue(status, priority DESC, created_at);
CREATE INDEX IF NOT EXISTS idx_task_queue_lease_expiry
    ON task_queue(status, lease_expires_at);

CREATE UNIQUE INDEX IF NOT EXISTS idx_task_queue_admission_key ON task_queue(admission_key) WHERE admission_key IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_task_queue_run_id ON task_queue(run_id) WHERE run_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS agents (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    last_seen       TEXT NOT NULL,
    tasks_completed INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS work_logs (
    id         TEXT PRIMARY KEY,
    task_id    TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    agent_name TEXT NOT NULL DEFAULT '',
    event_type TEXT NOT NULL CHECK(event_type IN ('claim','progress','complete','release',
                                                  'quest_new','quest_side','quest_done',
                                                  'quest_switch','quest_lobby','token_usage')),
    summary    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_work_logs_task ON work_logs(task_id);
CREATE INDEX IF NOT EXISTS idx_work_logs_agent ON work_logs(agent_name);

CREATE TABLE IF NOT EXISTS designs (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    content     TEXT NOT NULL,
    author      TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT %s
                CHECK(status IN (%s)),
    reviewed_at TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS task_dependencies (
    id                  TEXT PRIMARY KEY,
    task_id             TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    depends_on_task_id  TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    created_at          TEXT NOT NULL,
    UNIQUE(task_id, depends_on_task_id),
    CHECK(task_id != depends_on_task_id)
);

CREATE TABLE IF NOT EXISTS release_dependencies (
    id                     TEXT PRIMARY KEY,
    release_id             TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    depends_on_release_id  TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    created_at             TEXT NOT NULL,
    UNIQUE(release_id, depends_on_release_id),
    CHECK(release_id != depends_on_release_id)
);

CREATE TABLE IF NOT EXISTS review_results (
    id            TEXT PRIMARY KEY,
    task_id       TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    release_id    TEXT,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected','structural_precondition_passed','unable_to_evaluate')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    source_sha    TEXT NOT NULL DEFAULT '',
    reviewed_at   TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    evidence_json TEXT NOT NULL DEFAULT '',
    CHECK(task_id IS NOT NULL OR (review_type = 'code' AND release_id IS NOT NULL AND length(release_id) > 0))
);

CREATE INDEX IF NOT EXISTS idx_review_results_task ON review_results(task_id);
CREATE INDEX IF NOT EXISTS idx_review_results_release
    ON review_results(release_id, review_type, created_at);

CREATE TABLE IF NOT EXISTS cost_records (
    id            TEXT PRIMARY KEY,
    task_id       TEXT NOT NULL,
    executor_name TEXT NOT NULL,
    model         TEXT NOT NULL DEFAULT '',
    input_tokens  INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    duration_ms   INTEGER NOT NULL DEFAULT 0,
    cost_usd      REAL NOT NULL DEFAULT 0.0,
    started_at    TEXT NOT NULL,
    completed_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_cost_records_task ON cost_records(task_id);

CREATE TABLE IF NOT EXISTS gate_checkpoints (
    task_id        TEXT PRIMARY KEY,
    lease_token    TEXT NOT NULL,
    workspace_path TEXT NOT NULL,
    workspace_uri  TEXT NOT NULL DEFAULT '',
    passed_gates   TEXT NOT NULL DEFAULT '[]',
    stage_output   TEXT NOT NULL DEFAULT '{}',
    retry_count    INTEGER NOT NULL DEFAULT 0,
    gate_names     TEXT NOT NULL DEFAULT '[]',
    created_at     TEXT NOT NULL,
    expires_at     TEXT NOT NULL,
    -- listed last, not beside the lease columns, so the column order of a
    -- fresh store matches the order ALTER TABLE ADD COLUMN produces on the
    -- v50->v51 upgrade of an existing store.
    required_engine TEXT NOT NULL DEFAULT '',
    model           TEXT NOT NULL DEFAULT '',
    execution_id    TEXT NOT NULL DEFAULT '',
    lease_generation TEXT NOT NULL DEFAULT '',
    command_id       TEXT NOT NULL DEFAULT '',
    gate_invocations TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE IF NOT EXISTS decisions (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    title         TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    decision_type TEXT NOT NULL DEFAULT 'technical'
                  CHECK(decision_type IN ('architectural','feature','technical','process','strategic')),
    status        TEXT NOT NULL DEFAULT 'proposed'
                  CHECK(status IN ('proposed','approved','implemented','rejected','superseded')),
    superseded_by TEXT NOT NULL DEFAULT '',
    rationale     TEXT NOT NULL DEFAULT '',
    alternatives  TEXT NOT NULL DEFAULT '[]',
    decided_by    TEXT NOT NULL DEFAULT 'human'
                  CHECK(decided_by IN ('human','agent')),
    impact_level  TEXT NOT NULL DEFAULT '',
    confidence    REAL NOT NULL DEFAULT 0.0,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_decisions_project_id ON decisions(project_id);

CREATE TABLE IF NOT EXISTS knowledge_relationships (
    id            TEXT PRIMARY KEY,
    source_id     TEXT NOT NULL,
    source_type   TEXT NOT NULL,
    target_id     TEXT NOT NULL,
    target_type   TEXT NOT NULL,
    relation_type TEXT NOT NULL
                  CHECK(relation_type IN ('supersedes','conflicts_with','influences','parent_child','related')),
    description   TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_rels_source ON knowledge_relationships(source_id);
CREATE INDEX IF NOT EXISTS idx_knowledge_rels_target ON knowledge_relationships(target_id);

CREATE TABLE IF NOT EXISTS knowledge_history (
    id            TEXT PRIMARY KEY,
    decision_id   TEXT NOT NULL,
    field_changed TEXT NOT NULL,
    old_value     TEXT NOT NULL DEFAULT '',
    new_value     TEXT NOT NULL DEFAULT '',
    changed_by    TEXT NOT NULL DEFAULT '',
    changed_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_history_decision ON knowledge_history(decision_id);
`, releaseStatusDefaultSQL, releaseStatusCheckSQL, designStatusDefaultSQL, designStatusCheckSQL) + workSessionsSchemaDDL + workspaceSchemaDDL + workerLivenessSchemaDDL + pendingEscalationsSchemaDDL + designAttestationSchemaDDL + adhocTaskSchemaDDL + schedulerCancelSchemaDDL + decisionRepositoryDDL + decisionClaimsSchemaDDL + processHoldSchemaDDL + decisionMigrationDDL + poolCoordinationDDL + worktreeClearanceHoldDDL

func quoteSQLString(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func quoteSQLStrings(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, quoteSQLString(value))
	}
	return strings.Join(quoted, ",")
}

func (e *SchemaVersionMismatchError) Error() string {
	return fmt.Sprintf(
		"database schema v%d, binary expects v%d — use a compatible weft version or, for a supported upgrade, open the store normally",
		e.Have, e.Want,
	)
}

// initSchema ensures the database has the correct schema.
//
// For a fresh database (no _weft_meta table): executes the full schema DDL
// and stamps the version.
//
// For an existing database: validates the table shape (rejecting a foreign/
// incompatible store), then attempts in-place migration for known version
// transitions. An unknown/older version outside the supported migration path
// yields a SchemaVersionMismatchError.
func (s *SQLiteStore) initSchema(open schemaMigrationOpen, upgraded bool) error {
	// Check if _weft_meta table exists.
	var count int
	err := s.db.QueryRowContext(open.sqlContext(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='_weft_meta'`,
	).Scan(&count)
	if err != nil {
		// DIAGNOSTIC: do not merge
		return fmt.Errorf("checking for _weft_meta table: %w", diagStepDB("initSchema.metaTableCount", s.db, err))
	}

	if count == 0 {
		if err := s.createFreshSchema(open.sqlContext()); err != nil {
			// DIAGNOSTIC: do not merge
			return diagStepDB("initSchema.createFreshSchema", s.db, err)
		}
	} else if err := s.verifySchemaVersion(open, upgraded); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifySchemaVersion", s.db, err)
	}
	if err := s.verifyProcessDrainSchema(); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifyProcessDrainSchema", s.db, err)
	}
	if err := s.verifyProcessRecoverySchema(); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifyProcessRecoverySchema", s.db, err)
	}
	if err := verifyExternalEffectRecoveryColumn(s.db); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifyExternalEffectRecoveryColumn", s.db, err)
	}
	if err := verifyReleaseCodeDeferralsSchema(s.db); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifyReleaseCodeDeferralsSchema", s.db, err)
	}
	if err := verifyDesignOperatorOverrideSchema(s.db); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifyDesignOperatorOverrideSchema", s.db, err)
	}
	if err := verifyTmpdirRecoveryDiscardSchema(s.db); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifyTmpdirRecoveryDiscardSchema", s.db, err)
	}
	if err := verifyPoolCoordinationSchema(s.db); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("initSchema.verifyPoolCoordinationSchema", s.db, err)
	}
	if count == 0 {
		// Fresh creation installed and validated the maintenance fences in its
		// schema transaction. Do not repeat that catalog pass on the same open.
		return nil
	}
	// DIAGNOSTIC: do not merge
	return diagStepDB("initSchema.repairDecisionMigrationSchema", s.db, s.repairDecisionMigrationSchema(open.sqlContext()))
}

// createFreshSchema executes the schema DDL and records the version.
func (s *SQLiteStore) createFreshSchema(ctx context.Context) error {
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("createFreshSchema.begin", s.db, fmt.Errorf("beginning schema transaction: %w", err))
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, schema); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.execDDL", tx.conn, fmt.Errorf("executing schema DDL: %w", err))
	}

	if _, err := tx.Exec(
		`INSERT INTO _weft_meta (key, value) VALUES ('schema_version', ?)`,
		strconv.Itoa(SchemaVersion),
	); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.recordVersion", tx.conn, fmt.Errorf("recording schema version: %w", err))
	}

	if err := migrateV71ToV72(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.migrateV71ToV72", tx.conn, err)
	}
	if err := migrateV70ToV71(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.migrateV70ToV71", tx.conn, err)
	}
	if err := migrateExternalEffectRecoveryState(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.migrateExternalEffectRecoveryState", tx.conn, err)
	}
	if err := migrateReleaseCodeDeferrals(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.migrateReleaseCodeDeferrals", tx.conn, err)
	}
	if err := migrateDesignOperatorOverrides(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.migrateDesignOperatorOverrides", tx.conn, err)
	}
	if err := migrateTmpdirRecoveryDiscards(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.migrateTmpdirRecoveryDiscards", tx.conn, err)
	}

	if err := recordAdhocStoreIdentity(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.recordAdhocStoreIdentity", tx.conn, fmt.Errorf("recording ad hoc store identity: %w", err))
	}

	if err := recordDesignApprovalCutover(tx.Tx, model.DesignApprovalCutover{
		Kind: "design_attestation_cutover", Version: 1, SchemaVersion: 58,
		Mode: "fresh", CreatedAt: formatTime(time.Now()),
	}); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("createFreshSchema.recordDesignApprovalCutover", tx.conn, err)
	}
	// DIAGNOSTIC: do not merge
	return diagStepConn("createFreshSchema.commit", tx.conn, tx.Commit())
}

// ReportLegacyCompletionLocks is advisory at worker attachment, never on open.
func (s *SQLiteStore) ReportLegacyCompletionLocks(ctx context.Context) {
	s.reportLegacyCompletionLocks(ctx, s.db, "worker_registration")
}

func (s *SQLiteStore) reportLegacyCompletionLocks(ctx context.Context, reader querier, phase string) {
	unavailable := func(err error) {
		slog.DebugContext(ctx, "legacy completion-lock diagnostic unavailable", "phase", phase, "error", err)
	}
	const legacyPredicate = "locked_by <> '' AND NOT EXISTS (SELECT 1 FROM task_completion_locks WHERE task_id = tasks.id)"
	var count int
	if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE `+legacyPredicate).Scan(&count); err != nil {
		unavailable(err)
		return
	}
	if count == 0 {
		return
	}
	var path string
	if err := reader.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		unavailable(err)
		return
	}
	inspection := "Non-file-backed store: inspect tasks get output for locked_by; legacy locks have no task_completion_locks record."
	if path != "" {
		quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
		if strings.ContainsRune(path, 0) || strings.ContainsRune(s.projectRoot, 0) {
			unavailable(fmt.Errorf("cannot render NUL in legacy inspection command"))
			return
		}
		if count <= 10 {
			rows, err := reader.QueryContext(ctx, `SELECT id FROM tasks WHERE `+legacyPredicate+` ORDER BY id LIMIT 10`)
			if err != nil {
				unavailable(err)
				return
			}
			var commands []string
			for rows.Next() {
				var id string
				if err = rows.Scan(&id); err != nil {
					break
				}
				if strings.ContainsRune(id, 0) {
					err = fmt.Errorf("cannot render NUL in legacy task id")
					break
				}
				command := "env " + quote("WEFT_DB="+path) + " weft --db " + quote(path) + " tasks get --task-id " + quote(id)
				if s.projectRoot != "" {
					command = "(cd " + quote(s.projectRoot) + " && " + command + ")"
				}
				commands = append(commands, command)
			}
			if err == nil {
				err = rows.Err()
			}
			closeErr := rows.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				unavailable(err)
				return
			}
			inspection = strings.Join(commands, "; ")
		} else {
			// No public filter enumerates only locks lacking an acquisition record.
			inspection = "sqlite3 " + quote(path) + " " + quote("SELECT id, locked_by FROM tasks WHERE "+legacyPredicate+";")
		}
	}
	slog.WarnContext(ctx, "legacy completion locks require operator recovery", "phase", phase, "count", count, "inspection", inspection, "instruction", "Stop every weft daemon/worker/MCP and surviving executor for this project; run audited tasks unlock_legacy_completion_lock for every legacy lock before restarting workers.")
}
