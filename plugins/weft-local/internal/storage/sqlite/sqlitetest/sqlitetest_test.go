package sqlitetest

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newForceTaskStatusStore opens a fresh store with one project and returns the
// store, the project id, and the context the cases share.
func newForceTaskStatusStore(t *testing.T) (*sqlite.SQLiteStore, string, context.Context) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := sqlite.New(filepath.Join(tmpDir, "force.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	proj, err := store.CreateProject(ctx, model.CreateProject{Name: "force status"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return store, proj.ID, ctx
}

// TestForceTaskStatus_PreservesRowsAndPlantsForcedState is the control: the
// helper must leave the existing task rows (and their child rows) in place and
// plant the requested status/claimed_by on the target row.
func TestForceTaskStatus_PreservesRowsAndPlantsForcedState(t *testing.T) {
	store, projectID, ctx := newForceTaskStatusStore(t)
	db := store.DB()

	target, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "target"})
	if err != nil {
		t.Fatalf("create target task: %v", err)
	}
	other, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "other"})
	if err != nil {
		t.Fatalf("create other task: %v", err)
	}
	if _, err := store.CreateTaskProgress(ctx, model.CreateTaskProgress{TaskID: target.ID, Percentage: 5, Notes: "child"}); err != nil {
		t.Fatalf("create child progress: %v", err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: target.ID, DependsOnTaskID: other.ID}); err != nil {
		t.Fatalf("create child dependency: %v", err)
	}

	ForceTaskStatus(t, store, target.ID, "in_progress", "")

	var tasks, progress, deps int
	if err := db.QueryRow(`SELECT count(*) FROM tasks`).Scan(&tasks); err != nil {
		t.Fatalf("count tasks after helper: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM task_progress`).Scan(&progress); err != nil {
		t.Fatalf("count task_progress after helper: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM task_dependencies`).Scan(&deps); err != nil {
		t.Fatalf("count task_dependencies after helper: %v", err)
	}
	if tasks != 2 {
		t.Errorf("tasks count after helper = %d, want 2 (rows must survive the rebuild)", tasks)
	}
	if progress != 1 || deps != 1 {
		t.Errorf("child rows after helper = progress %d, deps %d; want 1, 1", progress, deps)
	}

	var status, claimedBy string
	if err := db.QueryRow(`SELECT status, claimed_by FROM tasks WHERE id = ?`, target.ID).Scan(&status, &claimedBy); err != nil {
		t.Fatalf("read forced row: %v", err)
	}
	if status != "in_progress" || claimedBy != "" {
		t.Errorf("forced row = status %q claimed_by %q, want in_progress and empty", status, claimedBy)
	}
}

// TestForceTaskStatus_PreservesAddedColumnAndValue pins the derived-shadow
// contract: a column added to the live tasks table (the real-world drift) must
// exist with its data after the rebuild. On a hand-copied shadow DDL the
// explicit INSERT column list silently omits the new column.
func TestForceTaskStatus_PreservesAddedColumnAndValue(t *testing.T) {
	store, projectID, ctx := newForceTaskStatusStore(t)
	db := store.DB()

	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "carrier"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN extra_note TEXT NOT NULL DEFAULT ''`); err != nil {
		t.Fatalf("add column to live tasks: %v", err)
	}
	if _, err := db.Exec(`UPDATE tasks SET extra_note = ? WHERE id = ?`, "keep me", task.ID); err != nil {
		t.Fatalf("seed added-column value: %v", err)
	}

	ForceTaskStatus(t, store, task.ID, "claimed", "")

	var got string
	if err := db.QueryRow(`SELECT extra_note FROM tasks WHERE id = ?`, task.ID).Scan(&got); err != nil {
		t.Fatalf("read added column after helper (column or value lost): %v", err)
	}
	if got != "keep me" {
		t.Errorf("added column value after helper = %q, want %q", got, "keep me")
	}
}

// TestForceTaskStatus_PreservesIndexes pins the index contract: every index
// defined on tasks must exist afterward. The helper captures the live index SQL
// and replays it, so a third index survives; the guard is against a future
// hand-copied list (the old helper recreated exactly two names and dropped the
// rest).
func TestForceTaskStatus_PreservesIndexes(t *testing.T) {
	store, projectID, ctx := newForceTaskStatusStore(t)
	db := store.DB()

	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "indexed"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, err := db.Exec(`CREATE INDEX idx_tasks_priority_probe ON tasks(priority)`); err != nil {
		t.Fatalf("create extra index: %v", err)
	}

	before := taskIndexNames(t, db)
	ForceTaskStatus(t, store, task.ID, "in_progress", "")
	after := taskIndexNames(t, db)

	if len(before) != len(after) {
		t.Fatalf("index set changed across helper: before %v, after %v", before, after)
	}
	for name := range before {
		if !after[name] {
			t.Errorf("index %q present before helper, missing after", name)
		}
	}
}

// TestForceTaskStatus_LeavesForeignKeysEnabled pins the AC6 invariant: the
// helper relaxes foreign_keys for its rebuild, so it must restore them before
// returning. A leaked OFF would let later DROP/INSERT cascades go unchecked.
func TestForceTaskStatus_LeavesForeignKeysEnabled(t *testing.T) {
	store, projectID, ctx := newForceTaskStatusStore(t)

	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, Title: "fk"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	ForceTaskStatus(t, store, task.ID, "in_progress", "")

	var fk int
	if err := store.DB().QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("read PRAGMA foreign_keys after helper: %v", err)
	}
	if fk != 1 {
		t.Errorf("PRAGMA foreign_keys after helper = %d, want 1", fk)
	}
}

func taskIndexNames(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'tasks' AND sql IS NOT NULL`)
	if err != nil {
		t.Fatalf("list indexes on tasks: %v", err)
	}
	defer func() { _ = rows.Close() }()
	names := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan index name: %v", err)
		}
		names[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate indexes on tasks: %v", err)
	}
	return names
}

// newGuardedDerivationDB opens a throwaway store for the derivation guards.
func newGuardedDerivationDB(t *testing.T) *sql.DB {
	t.Helper()
	store, _, _ := newForceTaskStatusStore(t)
	return store.DB()
}

// TestDeriveShadowColumns_RefusesHiddenGeneratedColumn proves the derivation
// refuses rather than silently dropping a column table_info hides.
func TestDeriveShadowColumns_RefusesHiddenGeneratedColumn(t *testing.T) {
	db := newGuardedDerivationDB(t)
	if _, err := db.Exec(`CREATE TABLE t_virtual (base INTEGER, virt INTEGER GENERATED ALWAYS AS (base * 2) VIRTUAL)`); err != nil {
		t.Fatalf("create table with generated column: %v", err)
	}
	_, err := deriveShadowColumns(db, "t_virtual")
	if err == nil {
		t.Fatal("deriveShadowColumns accepted a table with a hidden generated column")
	}
	if !strings.Contains(err.Error(), "hidden/generated") {
		t.Errorf("error = %q, want it to mention hidden/generated columns", err)
	}
}

// TestDeriveShadowColumns_RefusesUniqueConstraint proves the derivation
// refuses a UNIQUE constraint whose auto-index has no re-creatable SQL.
func TestDeriveShadowColumns_RefusesUniqueConstraint(t *testing.T) {
	db := newGuardedDerivationDB(t)
	if _, err := db.Exec(`CREATE TABLE t_unique (code TEXT UNIQUE)`); err != nil {
		t.Fatalf("create table with UNIQUE column: %v", err)
	}
	_, err := deriveShadowColumns(db, "t_unique")
	if err == nil {
		t.Fatal("deriveShadowColumns accepted a table with a UNIQUE constraint")
	}
	if !strings.Contains(err.Error(), "origin 'u'") {
		t.Errorf("error = %q, want it to mention a UNIQUE-constraint index", err)
	}
}

// TestDeriveShadowColumns_RefusesCollate proves the derivation refuses a
// COLLATE clause, which table_info does not report and the shadow cannot carry.
func TestDeriveShadowColumns_RefusesCollate(t *testing.T) {
	db := newGuardedDerivationDB(t)
	if _, err := db.Exec(`CREATE TABLE t_collate (name TEXT COLLATE NOCASE)`); err != nil {
		t.Fatalf("create table with COLLATE column: %v", err)
	}
	_, err := deriveShadowColumns(db, "t_collate")
	if err == nil {
		t.Fatal("deriveShadowColumns accepted a table with a COLLATE clause")
	}
	if !strings.Contains(err.Error(), "COLLATE") {
		t.Errorf("error = %q, want it to mention COLLATE", err)
	}
}

// TestDeriveShadowColumns_AcceptsPlainTable is the positive control: a plain
// table derives cleanly, keeping name, type, NOT NULL, DEFAULT and primary key.
func TestDeriveShadowColumns_AcceptsPlainTable(t *testing.T) {
	db := newGuardedDerivationDB(t)
	if _, err := db.Exec(`CREATE TABLE t_plain (id TEXT PRIMARY KEY, note TEXT NOT NULL DEFAULT 'x', n INTEGER)`); err != nil {
		t.Fatalf("create plain table: %v", err)
	}
	columns, err := deriveShadowColumns(db, "t_plain")
	if err != nil {
		t.Fatalf("deriveShadowColumns refused a plain table: %v", err)
	}
	if len(columns) != 3 {
		t.Fatalf("derived %d columns, want 3: %v", len(columns), columns)
	}
	want := map[string]string{
		"id":   `"id" TEXT PRIMARY KEY`,
		"note": `"note" TEXT NOT NULL DEFAULT 'x'`,
		"n":    `"n" INTEGER`,
	}
	for _, c := range columns {
		if want[c.name] != c.ddl {
			t.Errorf("column %q ddl = %q, want %q", c.name, c.ddl, want[c.name])
		}
	}
}

// TestDeriveShadowColumns_AcceptsCollateSubstringInIdentifier guards the COLLATE
// refusal against matching the keyword inside an identifier: a column named
// collated_at declares no collation and must derive cleanly.
func TestDeriveShadowColumns_AcceptsCollateSubstringInIdentifier(t *testing.T) {
	db := newGuardedDerivationDB(t)
	if _, err := db.Exec(`CREATE TABLE t_collated (id TEXT PRIMARY KEY, collated_at TEXT)`); err != nil {
		t.Fatalf("create table with collated_at column: %v", err)
	}
	if _, err := deriveShadowColumns(db, "t_collated"); err != nil {
		t.Fatalf("deriveShadowColumns refused a table whose only COLLATE text is an identifier: %v", err)
	}
}

// TestDeriveShadowColumns_RefusesCompositePrimaryKey pins the loud refusal for a
// multi-column primary key, which per-column PRIMARY KEY clauses cannot express.
func TestDeriveShadowColumns_RefusesCompositePrimaryKey(t *testing.T) {
	db := newGuardedDerivationDB(t)
	if _, err := db.Exec(`CREATE TABLE t_composite (a TEXT, b TEXT, PRIMARY KEY (a, b))`); err != nil {
		t.Fatalf("create table with composite primary key: %v", err)
	}
	_, err := deriveShadowColumns(db, "t_composite")
	if err == nil {
		t.Fatal("deriveShadowColumns accepted a table with a composite primary key")
	}
	if !strings.Contains(err.Error(), "composite primary key") {
		t.Errorf("error = %q, want it to mention composite primary key", err)
	}
}
