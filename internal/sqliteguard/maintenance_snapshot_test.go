package sqliteguard

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDecisionMigrationBackupIncludesWAL(t *testing.T) {
	db, _, err := Open(filepath.Join(t.TempDir(), "source.db"), "control", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA journal_mode=WAL;PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE control(singleton INTEGER PRIMARY KEY,phase TEXT,epoch INTEGER,plan BLOB,permit_active INTEGER,migration_id TEXT,source_fingerprint TEXT,mapping_digest TEXT,provider_namespace TEXT,repo_root TEXT);
 INSERT INTO control VALUES(1,'legacy',0,'{}',0,'','','','','');
 CREATE TABLE records(id TEXT,value BLOB,note TEXT,number REAL);
 INSERT INTO records VALUES('retained',X'00ff','original',1.5);`); err != nil {
		t.Fatal(err)
	}
	var sourcePath string
	var seq int
	var name string
	if err = db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &sourcePath); err != nil {
		t.Fatal(err)
	}
	wal, err := os.Stat(sourcePath + "-wal")
	if err != nil || wal.Size() == 0 {
		t.Fatal("fixture has no uncheckpointed WAL", err)
	}
	owner := NewOwner(db, Config{Control: "control"})
	exporter, ok := any(owner).(interface {
		Snapshot(context.Context, []string, string) (struct {
			Tables      []struct{ Rows [][]any }
			Fingerprint string
		}, error)
	})
	if !ok {
		t.Fatal("owner snapshot port missing")
	}
	target := filepath.Join(t.TempDir(), "backup.db")
	first, err := exporter.Snapshot(t.Context(), []string{"records"}, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Tables) != 1 || len(first.Tables[0].Rows) != 1 {
		t.Fatal("snapshot omitted source row", first)
	}
	copyDB, err := sql.Open("sqlite", "file:"+target+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copyDB.Close() }()
	var value []byte
	var note string
	if err = copyDB.QueryRow(`SELECT value,note FROM records WHERE id='retained'`).Scan(&value, &note); err != nil || note != "original" || len(value) != 2 || value[1] != 255 {
		t.Fatal("backup lost WAL data", value, note, err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("backup permissions", info, err)
	}
	// Own progress is deliberately outside the selected source tables.
	if _, err = db.Exec(`UPDATE control SET epoch=epoch+1`); err != nil {
		t.Fatal(err)
	}
	second, err := exporter.Snapshot(t.Context(), []string{"records"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint != second.Fingerprint {
		t.Fatal("own progress changed source fingerprint")
	}
	before, _ := json.Marshal(first.Tables)
	after, _ := json.Marshal(second.Tables)
	if string(before) != string(after) {
		t.Fatal("snapshot changed original values")
	}
	if _, err = db.Exec(`UPDATE records SET note='changed'`); err != nil {
		t.Fatal(err)
	}
	drifted, err := exporter.Snapshot(t.Context(), []string{"records"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if drifted.Fingerprint == first.Fingerprint {
		t.Fatal("source drift was not detected")
	}
	if _, err = db.Exec(`CREATE INDEX records_note ON records(note)`); err != nil {
		t.Fatal(err)
	}
	indexed, err := exporter.Snapshot(t.Context(), []string{"records"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if indexed.Fingerprint == drifted.Fingerprint {
		t.Fatal("source schema drift was not detected")
	}
}
