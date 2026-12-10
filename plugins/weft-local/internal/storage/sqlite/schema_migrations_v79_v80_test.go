package sqlite

import (
	"path/filepath"
	"testing"
)

func TestWorktreeClearanceMigration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "released.db")
	db := releasedProcessSchema71(t, path)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// Walk the registry so any step another change inserts below the clearance
	// step is part of the released fixture.
	for _, step := range migrationSteps {
		if step.from < 71 || step.to >= worktreeClearanceSchemaVersion {
			continue
		}
		if err := step.exec(tx); err != nil {
			t.Fatalf("migrate released fixture %d->%d: %v", step.from, step.to, err)
		}
	}
	if _, err := tx.Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, worktreeClearanceSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var version int
	if err := upgraded.db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != SchemaVersion || RegisteredSchemaVersion() != version {
		t.Errorf("upgrade schema version=%d registered=%d err=%v, want %d", version, RegisteredSchemaVersion(), err, SchemaVersion)
	}
	// The upgrading store must materialize the new table with the same DDL the
	// fresh schema does.
	fresh := newTestStore(t)
	const name = "worktree_clearance_holds"
	var upgradeDDL, freshDDL string
	query := "SELECT sql FROM sqlite_schema WHERE name=?"
	if err := upgraded.db.QueryRow(query, name).Scan(&upgradeDDL); err != nil {
		t.Fatalf("upgraded %s: %v", name, err)
	}
	if err := fresh.db.QueryRow(query, name).Scan(&freshDDL); err != nil {
		t.Fatalf("fresh %s: %v", name, err)
	}
	if normalizedDispatchDDL(upgradeDDL) != normalizedDispatchDDL(freshDDL) {
		t.Errorf("fresh %s differs from upgrade:\nfresh: %s\nupgrade: %s", name, freshDDL, upgradeDDL)
	}
	// The live hold table accepts a canonical row and rejects an empty path.
	if _, err := upgraded.db.Exec(`INSERT INTO worktree_clearance_holds(hold_id,workspace_path,task_id,run_id,owner,acquired_at,expires_at) VALUES('hold','/repo/tree','task','run','owner','stamp','stamp')`); err != nil {
		t.Fatalf("valid clearance hold insert: %v", err)
	}
	if _, err := upgraded.db.Exec(`INSERT INTO worktree_clearance_holds(hold_id,workspace_path,task_id,run_id,owner,acquired_at,expires_at) VALUES('hold2','','task','run','owner','stamp','stamp')`); err == nil {
		t.Error("empty workspace path accepted")
	}
}
