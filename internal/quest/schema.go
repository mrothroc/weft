package quest

import (
	"context"
	"fmt"
	"strings"
)

// SchemaVersion is the current on-disk schema version of quest.db. Version 2
// losslessly and idempotently normalizes historical variable-precision
// RFC3339Nano timestamps to core/timefmt's canonical fixed-width form so
// lexical ORDER BY matches chronological order. Version 3 idempotently rewrites
// legacy empty-string parent_quest_id values to SQL NULL so a cleared parent is
// a real absence of a reference rather than an FK-shaped empty string that
// foreign_keys=ON refuses. Fresh databases are stamped at SchemaVersion by
// initSchema and therefore need no migration.
const SchemaVersion = 3

// schema is the complete DDL for a fresh quest.db at SchemaVersion.
//
// SchemaVersion tracks data-normalization migrations as well as DDL: version 3
// adds no DDL, but the parent_quest_id normalization below is gated the same way
// so it runs exactly once per legacy database.
//
// The table shapes mirror plugins/weft-local/internal/storage/sqlite/schema.go
// (the quests/strands/quest_journal tables, lines ~290-338) column-for-column
// so the later data cutover copies rows preserving IDs/timestamps and a core
// quest service reads the same shape. Only these four tables are materialized:
// no SDLC tables, no daemon tables.
var schema = fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS _quest_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS quests (
    id               TEXT PRIMARY KEY,
    workstream       TEXT NOT NULL DEFAULT 'main',
    name             TEXT NOT NULL,
    description      TEXT DEFAULT '',
    status           TEXT NOT NULL DEFAULT %s
                     CHECK(status IN (%s)),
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

CREATE INDEX IF NOT EXISTS idx_quests_workstream ON quests(workstream);

CREATE TABLE IF NOT EXISTS strands (
    id               TEXT PRIMARY KEY,
    quest_id         TEXT NOT NULL REFERENCES quests(id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    description      TEXT DEFAULT '',
    status           TEXT NOT NULL DEFAULT %s
                     CHECK(status IN (%s)),
    token_budget     INTEGER NOT NULL DEFAULT 0,
    tokens_used      INTEGER NOT NULL DEFAULT 0,
    parent_strand_id TEXT REFERENCES strands(id),
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL,
    completed_at     TEXT,
    archived_at      TEXT
);

CREATE INDEX IF NOT EXISTS idx_strands_quest ON strands(quest_id);

CREATE TABLE IF NOT EXISTS quest_journal (
    id           TEXT PRIMARY KEY,
    quest_id     TEXT NOT NULL REFERENCES quests(id) ON DELETE CASCADE,
    strand_id    TEXT REFERENCES strands(id),
    event_type   TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_quest_journal_quest ON quest_journal(quest_id);
`,
	quoteSQLString(string(QuestStatusActive)), quoteSQLStrings(QuestStatuses()),
	quoteSQLString(string(StrandStatusActive)), quoteSQLStrings(StrandStatuses()),
)

// initSchema materializes the four quest tables and stamps the schema version
// into _quest_meta. It is idempotent: the DDL uses IF NOT EXISTS and the
// version stamp uses INSERT OR IGNORE.
func initSchema(ctx context.Context, ex execer) error {
	if _, err := ex.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("initializing quest schema: %w", err)
	}
	if _, err := ex.ExecContext(ctx,
		`INSERT OR IGNORE INTO _quest_meta (key, value) VALUES ('schema_version', ?)`,
		fmt.Sprintf("%d", SchemaVersion),
	); err != nil {
		return fmt.Errorf("stamping quest schema version: %w", err)
	}
	return nil
}

// quoteSQLString returns value wrapped in single quotes with any embedded
// single quotes doubled, safe for embedding a fixed internal literal in DDL.
func quoteSQLString(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// quoteSQLStrings returns a comma-separated list of quoted values for a SQL
// IN (...) clause. Used to render the status CHECK-constraint enum sets.
func quoteSQLStrings(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = quoteSQLString(v)
	}
	return strings.Join(quoted, ", ")
}
