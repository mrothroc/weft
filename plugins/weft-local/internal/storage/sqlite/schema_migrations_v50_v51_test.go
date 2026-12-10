package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"
)

// TestMigrationV50ToV51 upgrades a frozen v50 database and pins the checkpoint
// escalation contract: gate_checkpoints gains required_engine and model,
// historical rows survive byte-for-byte, a checkpoint written before the
// migration reads the empty string for both (the migration invents no engine),
// the upgraded table matches a fresh store's column set, and reopening the
// migrated store changes nothing.
func TestMigrationV50ToV51(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/schema_v50.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	// A checkpoint in the v50 shape (no engine columns) that must survive.
	if _, err = db.Exec(`INSERT INTO gate_checkpoints
		(task_id,lease_token,workspace_path,workspace_uri,passed_gates,stage_output,retry_count,gate_names,created_at,expires_at)
		VALUES('task-retained','lease-retained','/ws/retained','uri://retained','[]','{}',3,'["verification"]','2026-10-01T00:00:00Z','2026-10-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	before := snapshotCheckpointV50Columns(t, db)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	// Every seeded value survived the widening untouched.
	if after := snapshotCheckpointV50Columns(t, s.DB()); !reflect.DeepEqual(before, after) {
		t.Fatalf("migration changed historical checkpoint rows: before=%v after=%v", before, after)
	}
	// The pre-existing row has no recorded engine: the migration must not
	// fabricate one, so both new columns read the empty string for it.
	var engine, model string
	if err = s.DB().QueryRow(
		`SELECT required_engine, model FROM gate_checkpoints WHERE task_id='task-retained'`,
	).Scan(&engine, &model); err != nil {
		t.Fatalf("engine columns missing after migration: %v", err)
	}
	if engine != "" || model != "" {
		t.Fatalf("migration fabricated engine=%q model=%q for a pre-existing checkpoint", engine, model)
	}
	// Both columns exist and their declared default is the empty string, so a
	// future INSERT that omits them is not NULL.
	defaults := checkpointColumnDefaults(t, s.DB())
	for _, col := range []string{"required_engine", "model"} {
		got, ok := defaults[col]
		if !ok {
			t.Fatalf("gate_checkpoints.%s missing after migration; columns=%v", col, sortedKeys(defaults))
		}
		if got != "''" {
			t.Fatalf("gate_checkpoints.%s default = %s, want ''", col, got)
		}
	}
	var version string
	if err = s.DB().QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("migrated version = %s, want %d", version, SchemaVersion)
	}
	// The upgraded table has exactly the columns a fresh install has.
	upgraded, err := dbTableColumns(s.DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	fresh := newTestStore(t)
	freshCols, err := dbTableColumns(fresh.DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(upgraded, freshCols) {
		t.Fatalf("fresh/upgraded gate_checkpoints columns differ: upgraded=%v fresh=%v", upgraded, freshCols)
	}
	// Reopening runs the migration steps again: it must be a no-op, not a
	// second ALTER (which would duplicate a column) or a data change.
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := dbTableColumns(s.DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reopened, upgraded) {
		t.Fatalf("reopen changed gate_checkpoints columns: first=%v second=%v", upgraded, reopened)
	}
	if !reflect.DeepEqual(before, snapshotCheckpointV50Columns(t, s.DB())) {
		t.Fatal("reopen changed historical checkpoint values")
	}
}

// snapshotCheckpointV50Columns captures every seeded value of the v50
// gate_checkpoints columns. The v50 column list is explicit (not "*") so the
// post-migration projection still lines up with the pre-migration snapshot.
func snapshotCheckpointV50Columns(t *testing.T, db *sql.DB) [][]any {
	t.Helper()
	return snapshotMigrationTableColumns(t, db, "gate_checkpoints", []string{
		"task_id", "lease_token", "workspace_path", "workspace_uri",
		"passed_gates", "stage_output", "retry_count", "gate_names",
		"created_at", "expires_at",
	})
}

// checkpointColumnDefaults returns each gate_checkpoints column's declared
// default from PRAGMA table_info, keyed by column name. Columns with no
// declared default are absent from the map.
func checkpointColumnDefaults(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(gate_checkpoints)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string]string{}
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dfltValue, &pk); err != nil {
			t.Fatal(err)
		}
		if dfltValue.Valid {
			out[name] = dfltValue.String
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// sortedKeys returns the map's keys in sorted order, for a deterministic
// failure message.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
