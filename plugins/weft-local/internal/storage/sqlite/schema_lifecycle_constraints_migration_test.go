package sqlite

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestLifecycleRebuildCopySQL_PreservesEveryTaskColumn is a direct test of the
// INSERT...SELECT emitted by lifecycleRebuildCopySQL — both the hasLockedBy=true
// and hasLockedBy=false return paths — independent of any migration that happens
// to call it. The expected column set is DERIVED from the live tasks schema and
// from currentTaskRebuildDDL, never hand-listed, so a column added to one and
// not the other fails without anyone updating a list.
//
// It fails on the data-destroying mutation "estimated_hours -> 0 in the SELECT"
// on EITHER branch: the copied row no longer matches the value seeded in every
// column.
func TestLifecycleRebuildCopySQL_PreservesEveryTaskColumn(t *testing.T) {
	t.Run("hasLockedBy=true", func(t *testing.T) { runRebuildCopyRoundTrip(t, true, true) })
	t.Run("hasLockedBy=false", func(t *testing.T) { runRebuildCopyRoundTrip(t, false, true) })
	t.Run("pre-score source", func(t *testing.T) { runRebuildCopyRoundTrip(t, false, false) })
}

func runRebuildCopyRoundTrip(t *testing.T, hasLockedBy, hasWSJF bool) {
	t.Helper()
	label := "hasLockedBy=true"
	if !hasLockedBy {
		label = "hasLockedBy=false"
	}

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	var liveDDL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&liveDDL); err != nil {
		t.Fatalf("reading tasks DDL: %v", err)
	}
	liveCols := pragmaTableColumns(t, s.db, "tasks")
	vals := sentinelValuesFor(liveCols, tasksSentinelSpec)
	assertSentinelCoverage(t, liveCols, vals)

	sourceDDL := liveDDL
	if !hasLockedBy {
		// The pre-v34 source table predates locked_by. Derive it by removing the
		// single locked_by declaration line from the live DDL, so this stays a
		// one-step derivation rather than a second hand-written schema.
		sourceDDL = dropDDLLine(t, liveDDL, "locked_by ")
	}

	if !hasWSJF {
		oldDDL := strings.Replace(sourceDDL, taskWSJFDefinitions+",\n", "", 1)
		if oldDDL == sourceDDL {
			t.Fatal("fixture still contains the scorecard columns")
		}
		sourceDDL = oldDDL
	}

	// Create the rebuild target and capture its declared column tuples.
	if _, err := s.db.Exec(currentTaskRebuildDDL); err != nil {
		t.Fatalf("creating rebuild table: %v", err)
	}
	rebuildCols := pragmaTableColumns(t, s.db, "_tasks_lifecycle_rebuild")

	// The rebuild DDL must declare the same columns, with the same
	// type/nullability/default/pk, as the live tasks schema. A column added to
	// one and not the other fails here with no list to update.
	assertColumnTuplesMatch(t, label+" rebuild DDL vs live tasks", liveCols, rebuildCols)

	// The emitted SQL's column list must cover exactly the live columns, with
	// locked_by the only permitted substitution.
	if hasWSJF {
		assertCopySQLColumnList(t, label, currentTaskRebuildCopySQL(hasLockedBy, hasWSJF), liveCols, hasLockedBy)
	}

	// Build the source (pre-rebuild) table and populate it with one sentinel row.
	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling foreign keys: %v", err)
	}
	if _, err := s.db.Exec(`DROP TABLE tasks`); err != nil {
		t.Fatalf("dropping tasks: %v", err)
	}
	if _, err := s.db.Exec(sourceDDL); err != nil {
		t.Fatalf("creating source tasks table (%s): %v", label, err)
	}
	seedSentinelRow(t, s.db, "tasks", tasksSentinelSpec)

	// Execute the copy for real. This also catches a wholly dropped SELECT term
	// as a column-count mismatch ("N values for M columns").
	if _, err := s.db.Exec(currentTaskRebuildCopySQL(hasLockedBy, hasWSJF)); err != nil {
		t.Fatalf("%s: executing copy SQL: %v", label, err)
	}

	// Every column of the copied row must equal its seeded value. locked_by is
	// the only permitted exception: defaulted to '' when the source predates it.
	// vals is freshly built for this subtest, so mutating it here is safe.
	want := vals
	if !hasLockedBy {
		want["locked_by"] = ""
	}
	if !hasWSJF {
		for _, column := range strings.Split(taskWSJFColumns, ", ") {
			want[column] = nullSentinel
		}
	}
	assertEveryColumnPreserved(t, label, s.db, "_tasks_lifecycle_rebuild", liveCols, want)
}

// TestMigrateTasksLifecycleConstraints_TrueBranchPreservesColumns drives the
// hasLockedBy=true branch of the rebuild through the real migration entry point
// rather than calling lifecycleRebuildCopySQL directly. It forces the rebuild by
// removing the single in_progress CHECK line from a fresh current-schema tasks
// DDL, so the early-return gate does not fire while locked_by stays present.
//
// This is the branch that a rebuild with no test ever reaching it left
// uncovered: "estimated_hours -> 0" in the true-branch SELECT passed the whole
// package suite. It now fails here with the offending column named.
func TestMigrateTasksLifecycleConstraints_TrueBranchPreservesColumns(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	var liveDDL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&liveDDL); err != nil {
		t.Fatalf("reading tasks DDL: %v", err)
	}
	liveCols := pragmaTableColumns(t, s.db, "tasks")
	vals := sentinelValuesFor(liveCols, tasksSentinelSpec)
	assertSentinelCoverage(t, liveCols, vals)

	// Assert the active repair fixture exercises a scored task.
	for _, column := range []string{"wsjf_user_value", "wsjf_time_criticality", "wsjf_risk_reduction", "wsjf_job_size", "wsjf_scored_by", "wsjf_scored_at"} {
		if _, ok := vals[column]; !ok {
			t.Fatalf("scored lifecycle repair fixture has no %s", column)
		}
	}

	// Remove the one line carrying the in_progress lifecycle CHECK, leaving
	// locked_by in place: hasLifecycleConstraints becomes false, hasLockedByCol
	// stays true, and the rebuild runs down the hasLockedBy=true path.
	forcedDDL := dropDDLLine(t, liveDDL, "CHECK(status != 'in_progress'")

	rows, err := s.db.Query("SELECT sql FROM sqlite_schema WHERE type='trigger' AND tbl_name='tasks' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	var triggers []string
	for rows.Next() {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		triggers = append(triggers, ddl)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}

	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling foreign keys: %v", err)
	}
	if _, err := s.db.Exec(`DROP TABLE tasks`); err != nil {
		t.Fatalf("dropping tasks: %v", err)
	}
	if _, err := s.db.Exec(forcedDDL); err != nil {
		t.Fatalf("creating forced source tasks table: %v", err)
	}
	seedSentinelRow(t, s.db, "tasks", tasksSentinelSpec)
	for _, ddl := range triggers {
		if _, err := s.db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}

	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("reopening current-stamped repair fixture: %v", err)
	}
	if backups, err := filepath.Glob(dbPath + ".pre-migration-*.backup"); err != nil || len(backups) != 0 {
		t.Fatalf("current-stamped repair took a versioned backup: %v, %v", backups, err)
	}

	// The rebuild must have restored all three lifecycle CHECKs...
	var afterDDL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&afterDDL); err != nil {
		t.Fatalf("reading rebuilt tasks DDL: %v", err)
	}
	for _, want := range []string{"status != 'claimed'", "status != 'in_progress'", "status != 'completed'"} {
		if !strings.Contains(afterDDL, want) {
			t.Errorf("rebuilt tasks DDL missing %q:\n%s", want, afterDDL)
		}
	}
	// ...and the fixture must have taken the true branch (locked_by survived).
	hasLockedBy, err := taskColumnPresent(s.db, "locked_by")
	if err != nil {
		t.Fatalf("tasksHasLockedBy: %v", err)
	}
	if !hasLockedBy {
		t.Fatalf("fixture lost locked_by before the rebuild; the false branch would have run instead")
	}

	// Every column, locked_by included, must be carried forward unchanged.
	assertEveryColumnPreserved(t, "hasLockedBy=true (migration)", s.db, "tasks", liveCols, vals)
}
