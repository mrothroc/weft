# Weft SDLC Plugin Data Model

Current schema version: **34** (as of v8.6).

This data model is owned by the **`weft-local` SDLC plugin**
(`plugins/weft-local/internal/storage/sqlite/`). The weft host is a
domain-neutral workflow runner and does not own any of these tables — they
ship with the bundled SDLC plugin. Another installed storage plugin may store
the same conceptual entities in a different backend;
see [plugin-equivalence.md](plugin-equivalence.md) for the per-plugin
ownership matrix.

The CLI/MCP surfaces that read and write these tables (`weft tasks ...`,
`tasks action=...`, etc.) are routed to the active plugin via the CLI plugin
proxy (`internal/cli/pluginproxy/`) and the MCP plugin-tool catalog
(`internal/mcp/plugin_tool.go`). See
[`docs/specs/v8.6-plugin-command-migration.md`](specs/v8.6-plugin-command-migration.md)
for the routing contract.

## Entity Relationships

```
Projects
  |-- Releases (CASCADE delete, UNIQUE name per project)
  |     |-- Release Dependencies (CASCADE delete, UNIQUE pair, cycle detection)
  |-- Epics (CASCADE delete)
  |     |-- User Journeys (CASCADE delete)
  |-- Tasks (CASCADE delete)
  |     |-- release_id (SET NULL on release delete)
  |     |-- Designs (CASCADE delete, UNIQUE task_id)
  |     |-- Task Dependencies (CASCADE delete, UNIQUE pair, cycle detection)
  |     |-- Task Progress (CASCADE delete)
  |     |-- Task Status Log (CASCADE delete)
  |     |-- Work Logs (CASCADE delete, nullable task_id)
  |     |-- Review Results (CASCADE delete)
  |-- Decisions (CASCADE delete)

Quests (standalone, no project FK)
  |-- Strands (CASCADE delete)
  |-- Quest Journal (CASCADE delete)

Agents (standalone)
```

## Projects

```sql
CREATE TABLE projects (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','archived')),
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);
```

## Releases

```sql
CREATE TABLE releases (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'planned'
                CHECK(status IN ('planned','in_progress','deployed','cancelled','archived')),
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    UNIQUE(project_id, name)
);
```

## Epics

```sql
CREATE TABLE epics (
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
```

## User Journeys

```sql
CREATE TABLE user_journeys (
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
```

## Tasks

```sql
CREATE TABLE tasks (
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    release_id      TEXT REFERENCES releases(id) ON DELETE SET NULL,
    title           TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'todo'
                    CHECK(status IN ('todo','in_progress','blocked','completed','cancelled',
                                     'claimed','needs_design','design_ready','ready_for_implementation',
                                     'escalated')),
    priority        TEXT NOT NULL DEFAULT 'medium'
                    CHECK(priority IN ('critical','high','medium','low')),
    assigned_to     TEXT NOT NULL DEFAULT '',
    claimed_by      TEXT NOT NULL DEFAULT '',
    claimed_at      TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    completed_at    TEXT
);
```

**Task-specific behavior:**
- `completed_at` is auto-managed by the service layer: set when status transitions to `completed`, cleared when status transitions away from `completed`
- `release_id` is nullable: empty string in Go maps to NULL in SQLite
- `assigned_to` is a simple string (agent or person name), empty = unassigned
- `claimed_by` / `claimed_at` track task ownership; claim expires after 30 minutes if no progress logged
- Extended statuses support the design enforcement pipeline: `needs_design` → `design_ready` → `ready_for_implementation`

**`needs_design` flag on creation:**

The `CreateTask` struct has a `NeedsDesign bool` field. When `true`, the task is created in `needs_design` status instead of `todo`. This triggers the design enforcement lifecycle:

1. Task created with `needs_design=true` → status = `needs_design`
2. Agent stores a design → status auto-transitions to `design_ready`
3. Design review runs → APPROVED: `ready_for_implementation` | NEEDS_REVISION: back to `needs_design`
4. Task reaches `ready_for_implementation` → can now be claimed

Design enforcement is on by default: claiming a `needs_design` task is blocked until it reaches `ready_for_implementation`. There is no host-config toggle for this — `design.enforcement_enabled` is not a valid config key.

## Designs

```sql
CREATE TABLE designs (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    content     TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'draft'
                CHECK(status IN ('draft','approved','rejected')),
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);
```

**Design-specific behavior:**
- One design per task (UNIQUE constraint on `task_id`)
- `content` must be valid JSON, validated by the service layer
- `task_id` references a task; deleting the task cascades to delete the design
- Supports lookup by task ID via `GetDesignByTaskID`

## Task Dependencies

```sql
CREATE TABLE task_dependencies (
    id                  TEXT PRIMARY KEY,
    task_id             TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    depends_on_task_id  TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    created_at          TEXT NOT NULL,
    UNIQUE(task_id, depends_on_task_id),
    CHECK(task_id != depends_on_task_id)
);
```

**Task dependency behavior:**
- Directed edge: `task_id` depends on (is blocked by) `depends_on_task_id`
- Self-dependency prevented by CHECK constraint and service-layer validation
- Duplicate detection via UNIQUE constraint on `(task_id, depends_on_task_id)`
- Cycle detection via BFS before insert (service layer)
- Cascade delete: removing either task removes the dependency
- Direction queries: `blocked_by` (what this task depends on), `blocks` (tasks that depend on this one), `all` (both)

## Release Dependencies

```sql
CREATE TABLE release_dependencies (
    id                     TEXT PRIMARY KEY,
    release_id             TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    depends_on_release_id  TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    created_at             TEXT NOT NULL,
    UNIQUE(release_id, depends_on_release_id),
    CHECK(release_id != depends_on_release_id)
);
```

**Release dependency behavior:**
- Directed edge: `release_id` depends on (is blocked by) `depends_on_release_id`
- Self-dependency prevented by CHECK constraint and service-layer validation
- Duplicate detection via UNIQUE constraint on `(release_id, depends_on_release_id)`
- Cycle detection via BFS before insert (service layer)
- Cascade delete: removing either release removes the dependency
- Direction queries: `blocked_by` (releases this one depends on), `blocks` (releases that depend on this one), `all` (both)

## Decisions

```sql
CREATE TABLE decisions (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    title         TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    decision_type TEXT NOT NULL DEFAULT 'technical'
                  CHECK(decision_type IN ('architectural','feature','technical','process','strategic')),
    status        TEXT NOT NULL DEFAULT 'proposed'
                  CHECK(status IN ('proposed','approved','implemented','rejected','superseded')),
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);

CREATE INDEX idx_decisions_project ON decisions(project_id);
```

**Decision type values:**
- `architectural` -- system-level structural decisions (e.g., database choice, API style)
- `feature` -- product feature decisions (e.g., scope, behavior)
- `technical` -- implementation-level decisions (e.g., library choice, algorithm)
- `process` -- workflow and process decisions (e.g., branching strategy, review policy)
- `strategic` -- high-level direction decisions (e.g., priorities, partnerships)

**Status values:**
- `proposed` -- under consideration
- `approved` -- accepted but not yet acted on
- `implemented` -- actively in effect
- `rejected` -- declined
- `superseded` -- replaced by a later decision

**Decision-specific behavior:**
- Belongs to a project via `project_id` (CASCADE delete)
- Indexed by project for efficient listing (`idx_decisions_project`)
- `decision_type` defaults to `technical`
- `status` defaults to `proposed`

## Task Progress

```sql
CREATE TABLE task_progress (
    id         TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    percentage INTEGER NOT NULL CHECK(percentage BETWEEN 0 AND 100),
    notes      TEXT NOT NULL DEFAULT '',
    logged_at  TEXT NOT NULL
);

CREATE INDEX idx_task_progress_task ON task_progress(task_id);
```

Immutable append-only log. Agents log progress every 30-60 minutes to prevent claim timeout.

## Task Status Log

```sql
CREATE TABLE task_status_log (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    from_status TEXT NOT NULL,
    to_status   TEXT NOT NULL,
    changed_by  TEXT NOT NULL,
    changed_at  TEXT NOT NULL,
    reason      TEXT NOT NULL DEFAULT ''
);

CREATE INDEX idx_task_status_log_task ON task_status_log(task_id);
```

Immutable audit trail. Auto-created by the service layer on every task status transition.

## Agents

```sql
CREATE TABLE agents (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    last_seen       TEXT NOT NULL,
    tasks_completed INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL
);
```

Auto-created on first use (claim or progress log). No registration required.

## Work Logs

```sql
CREATE TABLE work_logs (
    id         TEXT PRIMARY KEY,
    task_id    TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    agent_name TEXT NOT NULL DEFAULT '',
    event_type TEXT NOT NULL CHECK(event_type IN ('claim','progress','complete','release',
                                                  'quest_new','quest_side','quest_done',
                                                  'quest_switch','quest_lobby')),
    summary    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX idx_work_logs_task ON work_logs(task_id);
CREATE INDEX idx_work_logs_agent ON work_logs(agent_name);
```

Immutable event log. `task_id` is nullable (quest events are not task-scoped).

## Review Results

```sql
CREATE TABLE review_results (
    id            TEXT PRIMARY KEY,
    task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','rejected')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    created_at    TEXT NOT NULL
);

CREATE INDEX idx_review_results_task ON review_results(task_id);
```

Immutable. Created by design/plan/code review handlers. `findings_json` stores the review findings as a JSON array.

## Quests

```sql
CREATE TABLE quests (
    id               TEXT PRIMARY KEY,
    workstream       TEXT NOT NULL DEFAULT 'main',
    name             TEXT NOT NULL,
    description      TEXT DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'active'
                     CHECK(status IN ('active','completed','archived','stowed','suspended','cooling')),
    token_budget     INTEGER NOT NULL DEFAULT 0,
    tokens_used      INTEGER NOT NULL DEFAULT 0,
    parent_quest_id  TEXT REFERENCES quests(id),
    stack_position   INTEGER,
    summary          TEXT DEFAULT '',
    stowed_at        TEXT,
    archived_at      TEXT,
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    completed_at     TEXT
);

CREATE INDEX idx_quests_workstream ON quests(workstream);
```

Cognitive focus tracking system. Not project-scoped.

## Strands

```sql
CREATE TABLE strands (
    id               TEXT PRIMARY KEY,
    quest_id         TEXT NOT NULL REFERENCES quests(id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    description      TEXT DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'active'
                     CHECK(status IN ('active','completed','archived','cooling')),
    token_budget     INTEGER NOT NULL DEFAULT 0,
    tokens_used      INTEGER NOT NULL DEFAULT 0,
    parent_strand_id TEXT REFERENCES strands(id),
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    completed_at     TEXT,
    archived_at      TEXT
);

CREATE INDEX idx_strands_quest ON strands(quest_id);
```

Sub-units of quests. Cascade-deleted when parent quest is deleted.

## Quest Journal

```sql
CREATE TABLE quest_journal (
    id           TEXT PRIMARY KEY,
    quest_id     TEXT NOT NULL REFERENCES quests(id) ON DELETE CASCADE,
    strand_id    TEXT REFERENCES strands(id),
    event_type   TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at   TEXT NOT NULL
);

CREATE INDEX idx_quest_journal_quest ON quest_journal(quest_id);
```

Immutable event log for quest lifecycle events.

## Metadata

```sql
CREATE TABLE _weft_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
```

Stores `schema_version` (integer as text). Binary refuses to start on version mismatch.

## Conventions

- All IDs are random 16-character hex strings
- All timestamps stored as **fixed-width** RFC 3339 UTC text (nine fractional digits), generated in Go via `core/timefmt.Format`, not SQLite defaults. `time.RFC3339Nano` must not be used for a stored value — it is variable-width, so lexical `ORDER BY` disagrees with chronological order. Reads use `timefmt.Parse`, which still accepts legacy variable-precision rows. See [timestamp encoding](architecture/timestamp-encoding.md)
- All entities have `created_at` and `updated_at`
- Optimistic concurrency on all updates via `WHERE updated_at = ?`
- Foreign key constraints enforced (`PRAGMA foreign_keys = ON`)
- WAL journal mode for concurrent reads
- `MaxOpenConns(1)` for modernc/sqlite single-writer safety
