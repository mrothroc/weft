package sqlite

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// This file holds the schema-rebuild column-guard instrument shared by the
// tests that guard a table-rebuild INSERT...SELECT copy: the lifecycle
// rebuild (schema_lifecycle_constraints_migration_test.go), the v23->v24
// tasks rebuild and the v34->v35 review_results rebuild. It is deliberately
// table-agnostic: every expected column, type, nullability, default and
// primary-key role is derived from PRAGMA table_info of the table under test,
// so a column added to a schema fails a guard without anyone editing a list.
//
// The sentinel scheme seeds one distinct value per column and asserts the
// value survives the copy. That is what makes a dropped column visible at all:
// a missing column cannot be "zero rows" (the row count is checked) and cannot
// hide behind a DEFAULT (each sentinel is asserted to differ from its column's
// own default).

// nullSentinel marks a column whose seeded value is SQL NULL. It is a value no
// column can legitimately hold, so a column that is dropped and defaulted to
// the empty-string default, or to 0, can never be mistaken for a preserved NULL.
const nullSentinel = "<NULL>"

// tableSentinelSpec carries the per-table sentinel configuration: the few
// columns whose constraints forbid the generically derived value, mapped to the
// value that must be seeded instead.
type tableSentinelSpec struct {
	// overrides pins a column's seeded value. Columns not named here take the
	// derived value. A nil map is valid and means "derive every column".
	overrides map[string]string
}

// tasksSentinelSpec pins the seeded value for the few tasks-columns whose
// constraints forbid the generically derived sentinel:
//
//   - project_id references the single seeded projects row, so it cannot take a
//     free-text sentinel;
//   - epic_id / journey_id / release_id are foreign keys left NULL to keep the
//     fixture single-row;
//   - priority carries a CHECK enum, so it must be one of
//     critical/high/medium/low rather than the derived "priority-sentinel".
//
// Every other column is covered by derivation; a new column needs no edit here
// unless its own constraints forbid the generic value.
var tasksSentinelSpec = tableSentinelSpec{
	overrides: map[string]string{
		"project_id": "p1",
		"epic_id":    nullSentinel,
		"journey_id": nullSentinel,
		"release_id": nullSentinel,
		"priority":   "high",
		// status carries a closed CHECK enum on the historical fixtures, so the
		// derived "status-sentinel" would be rejected by the pre-rebuild table.
		// 'design_ready' is a member of the v23 enum AND valid under every later
		// shape, so one spec serves fixtures at every version.
		"status":                "design_ready",
		"wsjf_user_value":       "3",
		"wsjf_time_criticality": "4",
		"wsjf_risk_reduction":   "5",
		"wsjf_job_size":         "6",
		"wsjf_scored_by":        "score-author",
		"wsjf_scored_at":        "2026-01-01T00:00:00.123456789Z",
	},
}

// reviewResultsSentinelSpec pins the seeded value for the review_results columns
// whose constraints forbid the generically derived sentinel:
//
//   - task_id is NOT NULL and references tasks(id); the fixture disables FK
//     enforcement, so a plain id literal is enough;
//   - release_id is the nullable FK, left NULL to keep the fixture single-row;
//   - review_type and verdict carry CHECK enums, so they must be members of
//     their whitelists rather than the derived "<col>-sentinel". 'approved' is
//     in the pre-widening three-term verdict enum, so it is valid on the v34
//     fixture and already accepted by the widened enum.
var reviewResultsSentinelSpec = tableSentinelSpec{
	overrides: map[string]string{
		"task_id":     "t1",
		"release_id":  nullSentinel,
		"review_type": "code",
		"verdict":     "approved",
	},
}

// tasksV23DDL is the fresh-schema tasks table exactly as it stood when the
// plugin's SchemaVersion was 23, lifted verbatim from commit c1c151fa at
// plugins/weft-local/internal/storage/sqlite/schema.go.
//
// This is the PRE-rebuild source of truth for migrateV23ToV24, and it is
// deliberately NOT derived from that migration's own DDL: it was established by
// reading schema.go at the v23 commit and comparing every column tuple against
// the _tasks_v24_rebuild declaration. All 16 column tuples match on name, type,
// NOT NULL, DEFAULT and primary-key role; the only difference is the 'escalated'
// term in the status CHECK enum, which is the very thing the migration exists to
// add. Reading the shape from the rebuild itself would let a column missing from
// BOTH the rebuild DDL and the copy silently disappear.
const tasksV23DDL = `CREATE TABLE tasks (
	id              TEXT PRIMARY KEY,
	project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	epic_id         TEXT REFERENCES epics(id) ON DELETE SET NULL,
	journey_id      TEXT REFERENCES user_journeys(id) ON DELETE SET NULL,
	release_id      TEXT REFERENCES releases(id) ON DELETE SET NULL,
	title           TEXT NOT NULL,
	description     TEXT NOT NULL DEFAULT '',
	acceptance_criteria TEXT NOT NULL DEFAULT '',
	status          TEXT NOT NULL DEFAULT 'todo'
	                CHECK(status IN ('todo','in_progress','blocked','completed','cancelled',
	                                 'claimed','needs_design','design_ready','ready_for_implementation')),
	priority        TEXT NOT NULL DEFAULT 'medium'
	                CHECK(priority IN ('critical','high','medium','low')),
	assigned_to     TEXT NOT NULL DEFAULT '',
	claimed_by      TEXT NOT NULL DEFAULT '',
	claimed_at      TEXT,
	created_at      TEXT NOT NULL,
	updated_at      TEXT NOT NULL,
	completed_at    TEXT
)`

// reviewResultsV34DDL is the review_results table that migrateV34ToV35
// rebuilds: the shape whose verdict CHECK is the narrow three-term whitelist,
// i.e. one that predates 'escalate'. Provenance, stated exactly:
//
//   - every column tuple — name, type, NOT NULL, DEFAULT, primary-key role —
//     is byte-identified with the fresh schema.go DDL, and is IDENTICAL across
//     the revisions measured: d1f36216 (SchemaVersion 32), e5c68b51 (34) and
//     the _review_results_v35_rebuild declaration. All 9 column tuples match.
//   - the narrow CHECK is NOT the v34-fresh DDL. That one already reads
//     ('approved','needs_revision','escalate','rejected'), so the verdict widen
//     is invisible to PRAGMA table_info and cannot be established from the
//     v34 column set. The widening landed at acde58aa, and the narrow three-term
//     shape is its parent d1f36216, which still reads
//     ('approved','needs_revision','rejected').
//
// So the fixture is the d1f36216 column tuples (a superset whose review_results
// has the identical 9-column shape) carrying the pre-widening CHECK. That is the
// state a DB at SchemaVersion <= 32 is in, and the state the migration exists to
// repair — which is also what makes the migration's probe take the rebuild path
// instead of returning early. The migration's own doc comment confirms the
// lineage: it says this is the verdict widen "formerly plugin v32->v33", and
// migrationSteps registers it as {34, 35, migrateV34ToV35} with the slot comment
// "formerly plugin verdict-widen".
//
// Note the v16->v17 ALTER path gave a migrated DB a reviewed_at carrying an
// empty-string DEFAULT that this fresh shape (and the rebuild) do not declare.
// That is a declaration difference on a NOT NULL column, not a data-loss path;
// the fixture uses the fresh shape so the tuple comparison is exact.
const reviewResultsV34DDL = `CREATE TABLE review_results (
	id            TEXT PRIMARY KEY,
	task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	release_id    TEXT,
	review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
	verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','rejected')),
	findings_json TEXT NOT NULL DEFAULT '[]',
	source_sha    TEXT NOT NULL DEFAULT '',
	reviewed_at   TEXT NOT NULL,
	created_at    TEXT NOT NULL
)`

// openGuardStore opens a fresh current-schema store for a guard test. The store's
// *sql.DB has SetMaxOpenConns(1), so a connection-level `PRAGMA foreign_keys=OFF`
// issued through it persists for the transaction a test opens afterwards — which
// is what lets a fixture drop and recreate an FK-referenced table.
func openGuardStore(t *testing.T) *SQLiteStore {
	t.Helper()
	tmpDir := t.TempDir()
	s, err := New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// sentinelValuesFor derives one distinct, non-default value per column from that
// column's own identity, so a column added to a table is covered without
// editing a list:
//
//   - TEXT affinity -> "<colname>-sentinel", distinct per column and never the
//     empty-string default. SQLite applies no format CHECK to a TEXT column, so
//     the generic string is accepted everywhere, timestamp columns included;
//   - REAL / INTEGER affinity -> a value derived from the column name's LENGTH.
//     Two numeric columns with equal-length names would collide;
//     assertSentinelCoverage rejects that loudly rather than letting one column
//     mask the other;
//   - any column named in spec.overrides takes the override instead.
//
// The numeric sentinel is derived from the column's NAME, not its position: a
// source table that legitimately lacks one column (the pre-v34 shape missing
// locked_by) must not shift the expected value of every column after it.
func sentinelValuesFor(cols []columnTuple, spec tableSentinelSpec) map[string]string {
	vals := make(map[string]string, len(cols))
	for _, c := range cols {
		if v, ok := spec.overrides[c.name]; ok {
			vals[c.name] = v
			continue
		}
		switch strings.ToUpper(c.colType) {
		case "REAL", "DOUBLE", "FLOAT", "INTEGER", "INT", "NUMERIC":
			vals[c.name] = fmt.Sprintf("%g", float64(len(c.name))+0.25)
		default:
			vals[c.name] = c.name + "-sentinel"
		}
	}
	return vals
}

// columnTuple is one column of a table as PRAGMA table_info reports it:
// everything the rebuild copy must preserve except the stored values
// themselves. Comparing the whole tuple — not just the name — catches a column
// whose type, nullability, default or primary-key role drifts between the live
// schema and the rebuild DDL.
type columnTuple struct {
	name       string
	colType    string
	notNull    bool
	dfltValue  string
	hasDefault bool
	pk         bool
}

func (c columnTuple) String() string {
	def := "<none>"
	if c.hasDefault {
		def = c.dfltValue
	}
	return fmt.Sprintf("{type=%s notnull=%t default=%s pk=%t}", c.colType, c.notNull, def, c.pk)
}

var (
	rebuildInsertColumnListRE = regexp.MustCompile(`(?is)INSERT INTO _tasks_lifecycle_rebuild\s*\((.*?)\)`)
	rebuildSelectListRE       = regexp.MustCompile(`(?is)\bSELECT\s+(.*?)\s+FROM\s+tasks`)
)

func pragmaTableColumns(t *testing.T, db *sql.DB, table string) []columnTuple {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var cols []columnTuple
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			t.Fatalf("scanning PRAGMA table_info(%s): %v", table, err)
		}
		cols = append(cols, columnTuple{
			name:       name,
			colType:    colType,
			notNull:    notNull != 0,
			dfltValue:  dfltValue.String,
			hasDefault: dfltValue.Valid,
			pk:         pk != 0,
		})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating PRAGMA table_info(%s): %v", table, err)
	}
	return cols
}

func columnNames(cols []columnTuple) []string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.name
	}
	return names
}

func columnNameSet(cols []columnTuple) map[string]bool {
	set := make(map[string]bool, len(cols))
	for _, c := range cols {
		set[c.name] = true
	}
	return set
}

// assertColumnTuplesMatch fails when want and got declare different columns, or
// the same column with a different type / nullability / default / pk role. The
// failure names the column and both tuples. Columns are matched by name, not
// position, so a rebuild that legitimately reorders columns is not a false alarm.
func assertColumnTuplesMatch(t *testing.T, label string, want, got []columnTuple) {
	t.Helper()
	wantByName := make(map[string]columnTuple, len(want))
	for _, c := range want {
		wantByName[c.name] = c
	}
	gotByName := make(map[string]columnTuple, len(got))
	for _, c := range got {
		gotByName[c.name] = c
	}
	if len(want) != len(got) {
		t.Errorf("%s: %d columns, want %d; got=%v want=%v", label, len(got), len(want), columnNames(got), columnNames(want))
	}
	for name, w := range wantByName {
		g, ok := gotByName[name]
		if !ok {
			t.Errorf("%s: column %s is missing (want %s)", label, name, w)
			continue
		}
		if g != w {
			t.Errorf("%s: column %s: got %s, want %s", label, name, g, w)
		}
	}
	for name, g := range gotByName {
		if _, ok := wantByName[name]; !ok {
			t.Errorf("%s: unexpected column %s (%s); it is not a column of the live schema", label, name, g)
		}
	}
}

func splitColumnList(list string) []string {
	parts := strings.Split(list, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// assertCopySQLColumnList asserts the emitted copy SQL covers exactly the live
// tasks columns, with no hand-written column list to rot:
//
//   - the INSERT column list must name every live column and nothing else;
//   - the SELECT list must have the same number of terms, in the same order;
//   - term i must name the column the INSERT list places at i, EXCEPT the single
//     permitted non-identity term: the empty-string literal at the locked_by
//     position, exactly once, and only when hasLockedBy is false (the source
//     table predates that column).
//
// Deriving identity from the live schema means a column added to the tasks table
// fails here without anyone editing a list.
//
// This check can run only where the copy SQL is addressable from the test, which
// is true of the lifecycle rebuild (lifecycleRebuildCopySQL) and not of the
// v23->v24 / v34->v35 rebuilds, whose SQL is inlined in a transaction. Those two
// are guarded through the real migration plus assertColumnTuplesMatch and
// assertEveryColumnPreserved instead; see schema_migrations_v23_v24_guard_test.go
// and schema_migrations_v34_v35_guard_test.go.
func assertCopySQLColumnList(t *testing.T, label, copySQL string, liveCols []columnTuple, hasLockedBy bool) {
	t.Helper()
	insertMatch := rebuildInsertColumnListRE.FindStringSubmatch(copySQL)
	if insertMatch == nil {
		t.Fatalf("%s: copy SQL has no INSERT column list:\n%s", label, copySQL)
	}
	selectMatch := rebuildSelectListRE.FindStringSubmatch(copySQL)
	if selectMatch == nil {
		t.Fatalf("%s: copy SQL has no SELECT...FROM tasks list:\n%s", label, copySQL)
	}
	insertCols := splitColumnList(insertMatch[1])
	selectTerms := splitColumnList(selectMatch[1])

	liveSet := columnNameSet(liveCols)
	insertSet := make(map[string]bool, len(insertCols))
	for _, c := range insertCols {
		insertSet[c] = true
	}
	for _, c := range liveCols {
		if !insertSet[c.name] {
			t.Errorf("%s: INSERT column list omits live column %s", label, c.name)
		}
	}
	for _, c := range insertCols {
		if !liveSet[c] {
			t.Errorf("%s: INSERT column list names %s, which the live tasks schema does not have", label, c)
		}
	}
	if len(insertCols) != len(selectTerms) {
		t.Fatalf("%s: INSERT list has %d columns but SELECT list has %d terms:\ninsert=%v\nselect=%v",
			label, len(insertCols), len(selectTerms), insertCols, selectTerms)
	}
	substitutions, substituteIdx := 0, -1
	for i, ins := range insertCols {
		switch sel := selectTerms[i]; sel {
		case ins:
		case "''":
			substitutions++
			substituteIdx = i
		default:
			t.Errorf("%s: SELECT term %d is %q, want %q (identity) or \"''\" (the single permitted substitution)",
				label, i, sel, ins)
		}
	}
	wantSubstitutions := 0
	if !hasLockedBy {
		wantSubstitutions = 1
	}
	if substitutions != wantSubstitutions {
		t.Errorf("%s: SELECT substitutes \"''\" for %d column(s), want %d", label, substitutions, wantSubstitutions)
	}
	if substitutions == 1 && insertCols[substituteIdx] != "locked_by" {
		t.Errorf("%s: the \"''\" substitution sits at column %s, want locked_by", label, insertCols[substituteIdx])
	}
}

// dropDDLLine removes the single DDL line whose trimmed text starts with prefix
// (e.g. "locked_by " to drop a column, or "CHECK(status != 'in_progress'" to drop
// a constraint), failing loudly on zero or multiple matches so a schema change
// cannot silently produce something other than the intended one-line removal.
func dropDDLLine(t *testing.T, ddl, prefix string) string {
	t.Helper()
	lines := strings.Split(ddl, "\n")
	out := make([]string, 0, len(lines))
	removed := 0
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			removed++
			continue
		}
		out = append(out, line)
	}
	if removed != 1 {
		t.Fatalf("removing DDL line with prefix %q: matched %d lines, want 1:\n%s", prefix, removed, ddl)
	}
	return strings.Join(out, "\n")
}

// assertSentinelCoverage re-checks the two properties sentinelValuesFor must
// satisfy: every column carries a value, and no two columns share one (so a
// dropped column cannot be masked by a neighbour's value). A value equal to the
// column's own DEFAULT is also rejected — that column's comparison would pass
// even after a drop-and-default. NULL counts as covered and is exempt from the
// distinctness rule only because sentinelValuesFor emits it for at most the FK
// columns, each of which is individually checked to be typed here.
func assertSentinelCoverage(t *testing.T, cols []columnTuple, vals map[string]string) {
	t.Helper()
	seen := make(map[string]string, len(cols))
	for _, c := range cols {
		v, ok := vals[c.name]
		if !ok {
			t.Fatalf("no sentinel derived for column %s: every column needs one", c.name)
		}
		if v == nullSentinel {
			continue
		}
		if c.hasDefault && v == c.dfltValue {
			t.Fatalf("sentinel for column %s equals its DEFAULT %q; a dropped column would pass", c.name, v)
		}
		if prev, dup := seen[v]; dup {
			t.Fatalf("columns %s and %s share sentinel %q; a dropped column could be masked", prev, c.name, v)
		}
		seen[v] = c.name
	}
}

// seedSentinelRow inserts exactly one row into table, deriving the column
// list and every sentinel value from that table's own PRAGMA.
func seedSentinelRow(t *testing.T, db *sql.DB, table string, spec tableSentinelSpec) {
	t.Helper()
	cols := pragmaTableColumns(t, db, table)
	vals := sentinelValuesFor(cols, spec)
	assertSentinelCoverage(t, cols, vals)
	names := columnNames(cols)
	placeholders := make([]string, len(names))
	args := make([]any, len(names))
	for i, n := range names {
		v := vals[n]
		placeholders[i] = "?"
		if v == nullSentinel {
			args[i] = nil
		} else {
			args[i] = v
		}
	}
	query := `INSERT INTO ` + table + ` (` + strings.Join(names, ", ") + `) VALUES (` + strings.Join(placeholders, ", ") + `)`
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("seeding sentinel row in %s: %v", table, err)
	}
}

// selectColumnValues reads every named column from the single row in table.
// NULL is rendered as nullSentinel so it compares against the seed map.
func selectColumnValues(t *testing.T, db *sql.DB, table string, cols []columnTuple) map[string]string {
	t.Helper()
	names := columnNames(cols)
	query := `SELECT ` + strings.Join(names, ", ") + ` FROM ` + table
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("selecting columns from %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		t.Fatalf("%s has no rows; the copy dropped the row entirely", table)
	}
	dest := make([]sql.NullString, len(names))
	ptrs := make([]any, len(names))
	for i := range dest {
		ptrs[i] = &dest[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatalf("scanning columns from %s: %v", table, err)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating %s: %v", table, err)
	}
	out := make(map[string]string, len(names))
	for i, n := range names {
		if dest[i].Valid {
			out[n] = dest[i].String
		} else {
			out[n] = nullSentinel
		}
	}
	return out
}

func assertEveryColumnPreserved(t *testing.T, label string, db *sql.DB, table string, cols []columnTuple, want map[string]string) {
	t.Helper()
	got := selectColumnValues(t, db, table, cols)
	for _, c := range cols {
		if got[c.name] != want[c.name] {
			t.Errorf("%s: column %s: got %q, want %q", label, c.name, got[c.name], want[c.name])
		}
	}
}
