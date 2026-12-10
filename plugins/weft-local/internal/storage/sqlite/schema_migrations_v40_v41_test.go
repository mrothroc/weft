package sqlite

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// rewindToV40 stamps the store's schema_version back to 40 and closes it so the
// next New() re-runs the v40->v41 migration against whatever rows were seeded.
func rewindToV40(t *testing.T, s *SQLiteStore) {
	t.Helper()
	removeAttestationCutoverForHistoricalFixture(t, s.db)
	if _, err := s.db.Exec(`UPDATE _weft_meta SET value = '40' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("rewinding schema_version to 40: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("closing store: %v", err)
	}
}

func rawString(t *testing.T, s *SQLiteStore, query string, args ...any) string {
	t.Helper()
	var got string
	if err := s.db.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return got
}

// TestMigrateV40ToV41_NormalizesVariablePrecision seeds legacy variable-precision
// and millisecond-precision timestamp strings, runs the migration, and asserts
// every value is rewritten to fixed nine-digit-fraction width AND that a raw
// ORDER BY (no rowid tiebreak) then sorts chronologically.
func TestMigrateV40ToV41_NormalizesVariablePrecision(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	// Seed work_logs (task_id nullable -> no FK setup needed) with three rows
	// whose created_at spellings are all in the SAME second but different widths:
	//   later sub-second (.5), earlier whole-second (no fraction), middle (.123).
	// Inserted out of chronological order so rowid cannot mask a sort defect.
	seed := []struct{ id, createdAt string }{
		{"wl-sub", "2026-01-01T00:00:05.5Z"},     // latest instant, trimmed to 1 digit
		{"wl-whole", "2026-01-01T00:00:05Z"},     // earliest instant, no fraction at all
		{"wl-milli", "2026-01-01T00:00:05.123Z"}, // middle instant, 3 digits
	}
	for _, r := range seed {
		if _, err := s.db.Exec(
			`INSERT INTO work_logs (id, task_id, agent_name, event_type, summary, created_at)
			 VALUES (?, NULL, 'agent', 'progress', ?, ?)`,
			r.id, r.id, r.createdAt,
		); err != nil {
			t.Fatalf("seeding %s: %v", r.id, err)
		}
	}

	rewindToV40(t, s)

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v40 rewind should auto-migrate: %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })

	if v := rawString(t, s2, `SELECT value FROM _weft_meta WHERE key = 'schema_version'`); v != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema_version = %q, want %d", v, SchemaVersion)
	}

	// Every seeded value must now be fixed 30-char width ("...05.NNNNNNNNNZ") and
	// parse back to the exact original instant (lossless re-spelling).
	wantWidth := len("2006-01-02T15:04:05.000000000Z")
	for _, r := range seed {
		got := rawString(t, s2, `SELECT created_at FROM work_logs WHERE id = ?`, r.id)
		if len(got) != wantWidth {
			t.Errorf("%s created_at = %q (width %d), want width %d", r.id, got, len(got), wantWidth)
		}
		orig, _ := time.Parse(time.RFC3339Nano, r.createdAt)
		migrated, perr := time.Parse(time.RFC3339Nano, got)
		if perr != nil {
			t.Errorf("%s migrated value %q does not parse: %v", r.id, got, perr)
			continue
		}
		if !orig.Equal(migrated) {
			t.Errorf("%s instant changed by migration: %v -> %v (%q)", r.id, orig, migrated, got)
		}
	}

	// Raw ORDER BY created_at ASC (no tiebreak) must now be chronological.
	rows, err := s2.db.Query(`SELECT id FROM work_logs ORDER BY created_at ASC`)
	if err != nil {
		t.Fatalf("raw ordered query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var order []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		order = append(order, id)
	}
	want := []string{"wl-whole", "wl-milli", "wl-sub"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("post-migration ORDER BY created_at ASC = %v, want %v", order, want)
	}
}

// TestMigrateV40ToV41_Idempotent confirms re-running the migration over
// already-fixed rows changes nothing and returns no error.
func TestMigrateV40ToV41_Idempotent(t *testing.T) {
	s := newTestStore(t) // fresh DB already at SchemaVersion with fixed-width writes
	ctx := context.Background()
	if _, err := s.CreateWorkLog(ctx, model.CreateWorkLog{
		AgentName: "agent", EventType: model.WorkLogEventProgress, Summary: "x",
	}); err != nil {
		t.Fatalf("CreateWorkLog: %v", err)
	}
	before := rawString(t, s, `SELECT created_at FROM work_logs LIMIT 1`)

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := migrateV40ToV41(tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("migrateV40ToV41 (idempotent run): %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	after := rawString(t, s, `SELECT created_at FROM work_logs LIMIT 1`)
	if before != after {
		t.Fatalf("idempotent migration changed value: %q -> %q", before, after)
	}
}

// TestMigrateV40ToV41_SkipsUnparseable proves that a corrupt/foreign timestamp
// value does NOT abort DB open: it is left untouched while valid rows normalize.
func TestMigrateV40ToV41_SkipsUnparseable(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if _, err := s.db.Exec(
		`INSERT INTO work_logs (id, task_id, agent_name, event_type, summary, created_at)
		 VALUES ('wl-bad', NULL, 'agent', 'progress', 'bad', 'not-a-timestamp'),
		        ('wl-good', NULL, 'agent', 'progress', 'good', '2026-01-01T00:00:05Z')`,
	); err != nil {
		t.Fatalf("seeding: %v", err)
	}
	rewindToV40(t, s)

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() must open despite an unparseable row, got: %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })

	if got := rawString(t, s2, `SELECT created_at FROM work_logs WHERE id = 'wl-bad'`); got != "not-a-timestamp" {
		t.Errorf("unparseable value should be left unchanged, got %q", got)
	}
	if got := rawString(t, s2, `SELECT created_at FROM work_logs WHERE id = 'wl-good'`); len(got) != len("2006-01-02T15:04:05.000000000Z") {
		t.Errorf("valid value should be normalized to fixed width, got %q", got)
	}
}

// TestMigrateV40ToV41_OCCSurvivesMigration proves optimistic-concurrency updates
// keep working across the migration: a task whose updated_at was stored in the
// legacy variable-precision form is normalized, so the OCC predicate
// (WHERE updated_at = ?, re-formatted from the read value) matches and the
// update does not spuriously conflict.
func TestMigrateV40ToV41_OCCSurvivesMigration(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	ctx := context.Background()

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "OCC Migration"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "occ target"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// Force a legacy variable-precision (whole-second, no fraction) updated_at.
	if _, err := s.db.Exec(
		`UPDATE tasks SET updated_at = '2026-01-01T00:00:05Z' WHERE id = ?`, task.ID,
	); err != nil {
		t.Fatalf("forcing legacy updated_at: %v", err)
	}
	rewindToV40(t, s)

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after rewind: %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })

	if got := rawString(t, s2, `SELECT updated_at FROM tasks WHERE id = ?`, task.ID); len(got) != len("2006-01-02T15:04:05.000000000Z") {
		t.Fatalf("updated_at not normalized: %q", got)
	}

	// Read-validate-write: use the migrated task's updated_at as the OCC token.
	// The store re-formats it via formatTime for the WHERE predicate; that must
	// match the migrated (fixed-width) stored value, so no spurious conflict.
	migrated, err := s2.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask after migration: %v", err)
	}
	newTitle := "occ updated"
	if _, err := s2.UpdateTask(ctx, task.ID, model.UpdateTaskData{
		Title:             &newTitle,
		ExpectedUpdatedAt: &migrated.UpdatedAt,
	}); err != nil {
		t.Fatalf("UpdateTask after migration must not conflict, got: %v", err)
	}
}

// TestMigrateV40ToV41_PerformanceRepresentativeSize validates the migration
// completes well within a conservative bound on a fixture far larger than any
// real local audit DB (design addendum: representative-size performance check).
func TestMigrateV40ToV41_PerformanceRepresentativeSize(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping migration performance fixture in -short mode")
	}
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	const rowsPerTable = 50000
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin seed: %v", err)
	}
	stmt, err := tx.Prepare(
		`INSERT INTO work_logs (id, task_id, agent_name, event_type, summary, created_at)
		 VALUES (?, NULL, 'agent', 'progress', '', ?)`)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	for i := 0; i < rowsPerTable; i++ {
		// Alternate whole-second (variable) and sub-second spellings so every row
		// needs a rewrite.
		ts := "2026-01-01T00:00:05Z"
		if i%2 == 0 {
			ts = fmt.Sprintf("2026-01-01T00:00:05.%dZ", i%1000)
		}
		if _, err := stmt.Exec(fmt.Sprintf("wl-%d", i), ts); err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed: %v", err)
	}

	migTx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin migration: %v", err)
	}
	start := time.Now()
	if err := migrateV40ToV41(migTx); err != nil {
		_ = migTx.Rollback()
		t.Fatalf("migrateV40ToV41: %v", err)
	}
	if err := migTx.Commit(); err != nil {
		t.Fatalf("commit migration: %v", err)
	}
	elapsed := time.Since(start)
	t.Cleanup(func() { _ = s.Close() })

	t.Logf("v40->v41 normalized %d work_logs rows in %s", rowsPerTable, elapsed)
	if elapsed > 30*time.Second {
		t.Fatalf("migration too slow on %d-row fixture: %s", rowsPerTable, elapsed)
	}
}
