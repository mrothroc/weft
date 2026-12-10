package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestMigrationV51ToV52PreservesSessions(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/schema_v51.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	cols := pragmaTableColumns(t, db, "work_sessions")
	spec := tableSentinelSpec{overrides: map[string]string{"status": "active"}}
	seedSentinelRow(t, db, "work_sessions", spec)
	before := selectColumnValues(t, db, "work_sessions", cols)
	// A surviving FK child and an extra index must not disappear in the rebuild.
	for _, stmt := range []string{
		`CREATE TABLE session_child_test(id TEXT PRIMARY KEY, session_id TEXT REFERENCES work_sessions(id) ON DELETE CASCADE)`,
		`INSERT INTO session_child_test VALUES('child','id-sentinel')`,
		`CREATE INDEX extra_session_test ON work_sessions(dirty_tree_hash)`,
		`INSERT INTO gate_checkpoints(task_id,lease_token,workspace_path,created_at,expires_at,required_engine,model) VALUES('task','lease','/ws','start','expiry','engine','model')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	checkpointCols, err := dbTableColumns(db, "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	checkpointBefore := snapshotMigrationTableColumns(t, db, "gate_checkpoints", checkpointCols)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	assertColumnTuplesMatch(t, "work-session rebuild", pragmaTableColumns(t, s.DB(), "work_sessions"), cols)
	assertEveryColumnPreserved(t, "work-session rebuild", s.DB(), "work_sessions", cols, before)
	if !reflect.DeepEqual(checkpointBefore, snapshotMigrationTableColumns(t, s.DB(), "gate_checkpoints", checkpointCols)) {
		t.Fatal("checkpoint predecessor fields changed")
	}
	var executionID string
	if err := s.DB().QueryRow(`SELECT execution_id FROM gate_checkpoints`).Scan(&executionID); err != nil {
		t.Fatalf("checkpoint execution identity missing: %v", err)
	}
	if executionID != "" {
		t.Fatal("migration fabricated execution identity")
	}
	for _, status := range []string{"revoked", "cancelled", "ended", "abandoned", "active"} {
		if _, err := s.DB().Exec(`UPDATE work_sessions SET status=?`, status); err != nil {
			t.Fatalf("terminal vocabulary %s rejected: %v", status, err)
		}
	}
	if _, err := s.DB().Exec(`UPDATE work_sessions SET status='unknown'`); err == nil {
		t.Fatal("unknown session status accepted")
	}
	var children, indexes, fk int
	if err := s.DB().QueryRow(`SELECT count(*) FROM session_child_test`).Scan(&children); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='extra_session_test'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if children != 1 || indexes != 1 || fk != 1 {
		t.Fatalf("rebuild lost child/index or FK enforcement: %d/%d/%d", children, indexes, fk)
	}
	rows, err := s.DB().Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Fatal("rebuild left foreign-key violations")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	fresh := newTestStore(t)
	freshCols, err := dbTableColumns(fresh.DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	upgradedCols, err := dbTableColumns(s.DB(), "gate_checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(freshCols, upgradedCols) {
		t.Fatalf("fresh/upgraded checkpoint column order differs: %v / %v", freshCols, upgradedCols)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	assertEveryColumnPreserved(t, "reopened sessions", s.DB(), "work_sessions", cols, before)
}

func TestWorkSessionLossTerminalStatuses(t *testing.T) {
	for _, status := range []string{"revoked", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			s := newWorkSessionStoreForTest(t)
			ws, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{AgentID: "worker", TaskID: "task", RepoRoot: "/root"})
			if err != nil {
				t.Fatal(err)
			}
			ended, err := s.EndWorkSession(t.Context(), ws.ID, model.EndWorkSession{Status: model.WorkSessionStatus(status)})
			if err != nil {
				t.Fatalf("loss terminal status rejected: %v", err)
			}
			if string(ended.Status) != status || ended.EndedAt == nil {
				t.Fatalf("loss session not closed: %+v", ended)
			}
			active, err := s.ListWorkSessions(t.Context(), storage.WorkSessionFilter{Status: model.WorkSessionStatusActive})
			if err != nil {
				t.Fatal(err)
			}
			if len(active) != 0 {
				t.Fatal("terminal loss session remains active")
			}
		})
	}
}

func TestMigrationSessionRenameIgnoresLeadingComment(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "comment.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE work_sessions(id TEXT PRIMARY KEY, status TEXT CHECK(status IN ('active','ended','abandoned')))`,
		`INSERT INTO work_sessions VALUES('session','active')`,
		`PRAGMA writable_schema=ON`,
		`UPDATE sqlite_master SET sql='/* work_sessions lineage */ ' || sql WHERE name='work_sessions'`,
		`PRAGMA writable_schema=OFF`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := widenWorkSessionStatuses(tx); err != nil {
		t.Fatalf("comment changed migration table target: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE work_sessions SET status='revoked' WHERE id='session'`); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationSessionRenamePreservesQuotedTableSupport(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "quoted.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE "work_sessions"(id TEXT PRIMARY KEY, status TEXT CHECK(status IN ('active','ended','abandoned')))`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := widenWorkSessionStatuses(tx); err != nil {
		t.Fatalf("quoted table support regressed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO work_sessions VALUES('session','cancelled')`); err != nil {
		t.Fatal(err)
	}
}
