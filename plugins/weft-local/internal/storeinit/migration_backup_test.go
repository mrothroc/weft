package storeinit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func migrationBackupFixture(t *testing.T, path string, oldVersion int, wal bool) *sql.DB {
	t.Helper()
	store, err := OpenSQLite(path, filepath.Dir(path), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if !wal {
		if _, err := db.Exec("PRAGMA journal_mode=DELETE"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("UPDATE _weft_meta SET value=? WHERE key='schema_version'", oldVersion); err != nil {
		t.Fatal(err)
	}
	switch oldVersion {
	case 39:
		if _, err := db.Exec(`
CREATE TABLE quests(id TEXT PRIMARY KEY, name TEXT);
CREATE TABLE strands(id TEXT PRIMARY KEY, quest_id TEXT REFERENCES quests(id));
CREATE TABLE quest_journal(id TEXT PRIMARY KEY, quest_id TEXT REFERENCES quests(id));
DROP TABLE design_operator_overrides;
DROP TABLE design_review_attestations;
DROP TABLE design_approval_grandfathers;
DELETE FROM _weft_meta WHERE key='design_attestation_cutover_v58';
INSERT INTO quests(id,name) VALUES('q1','legacy');
INSERT INTO strands(id,quest_id) VALUES('s1','q1');
INSERT INTO quest_journal(id,quest_id) VALUES('j1','q1');`); err != nil {
			t.Fatal(err)
		}
		if wal {
			if _, err := db.Exec("PRAGMA wal_autocheckpoint=0; PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO quests(id,name) VALUES('q2','WAL only')"); err != nil {
				t.Fatal(err)
			}
		}
	case 76:
		if _, err := db.Exec("DROP TABLE design_operator_overrides"); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestOpenSQLiteMigrationBackupIncludesUncheckpointedQuestRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sdlc.db")
	live := migrationBackupFixture(t, path, 39, true)
	main, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = main.Close() })
	var count int
	if err := main.QueryRow("SELECT count(*) FROM quests WHERE id='q2'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("fixture row was not WAL-only: count=%d, %v", count, err)
	}
	var notice string
	ctx := plugin.WithProgress(t.Context(), func(message string) {
		notice = message
		if err := live.QueryRow("SELECT count(*) FROM quests").Scan(&count); err != nil || count != 2 {
			t.Errorf("backup notice followed migration: count=%d, %v", count, err)
		}
	})
	store, err := OpenSQLiteContext(ctx, path, filepath.Dir(path), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	backups, err := filepath.Glob(path + ".pre-migration-v39-*.backup")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected one versioned backup, got %v, %v", backups, err)
	}
	if !strings.Contains(notice, backups[0]) {
		t.Fatalf("backup path absent from progress: %q", notice)
	}
	info, err := os.Stat(backups[0])
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("backup permissions: %v, %v", info, err)
	}
	copyDB, err := sql.Open("sqlite", "file:"+backups[0]+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = copyDB.Close() })
	for _, check := range []struct{ query, want string }{
		{"PRAGMA integrity_check", "ok"},
		{"SELECT value FROM _weft_meta WHERE key='schema_version'", "39"},
		{"SELECT name FROM quests WHERE id='q2'", "WAL only"},
		{"SELECT quest_id FROM strands WHERE id='s1'", "q1"},
		{"SELECT quest_id FROM quest_journal WHERE id='j1'", "q1"},
	} {
		var got string
		if err := copyDB.QueryRow(check.query).Scan(&got); err != nil || got != check.want {
			t.Errorf("%s = %q, %v; want %q", check.query, got, err, check.want)
		}
	}
	if err := live.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name IN ('quests','strands','quest_journal')").Scan(&count); err != nil || count != 0 {
		t.Fatalf("live quest tables count = %d, %v", count, err)
	}
}

func TestOpenSQLiteMigrationBackupFailureLeavesRollbackStoreUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sdlc.db")
	db := migrationBackupFixture(t, path, 39, false)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	original := path
	// The database and its native sidecars fit. The versioned backup name
	// exceeds NAME_MAX, so only backup publication is impossible.
	path = filepath.Join(dir, strings.Repeat("s", 218)+".db")
	if err := os.Rename(original, path); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	handle := NewLazyHandleContext(func(ctx context.Context) (storage.Store, error) {
		return OpenSQLiteContext(ctx, path, dir, false)
	}, nil)
	t.Cleanup(func() { _ = handle.Close() })
	store, openErr := handle.ResolveContext(t.Context())
	if store != nil {
		_ = store.Close()
	}
	var failed *sqliteguard.MigrationBackupError
	if store != nil || !errors.As(openErr, &failed) || failed.SourceVersion != 39 {
		t.Errorf("open with impossible backup destination = %v, %v", store, openErr)
	}
	after, err := os.ReadFile(path)
	if err != nil || sha256.Sum256(after) != sha256.Sum256(before) {
		t.Fatalf("rollback-journal database bytes changed: %v", err)
	}
	if t.Failed() {
		return
	}
	if err := os.Rename(path, original); err != nil {
		t.Fatal(err)
	}
	path = original
	if _, err := handle.ResolveContext(t.Context()); err != nil {
		t.Fatalf("same lazy handle did not retry: %v", err)
	}
}

func TestOpenSQLiteMigrationBackupFromV76IncludesDesignRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sdlc.db")
	source := migrationBackupFixture(t, path, 76, false)
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	for _, opener := range []func(string) (*sqlite.SQLiteStore, error){sqlite.NewReadOnly, sqlite.NewInspection} {
		opened, err := opener(path)
		var mismatch *sqlite.SchemaVersionMismatchError
		if opened != nil || !errors.As(err, &mismatch) || mismatch.Have != 76 {
			t.Fatalf("explicit read-only connection accepted an older schema: %v, %v", opened, err)
		}
	}
	// The additive v76 step now shares its upgrade path with the v85
	// designs rebuild. Admission backs up the original database once.
	store, err := OpenSQLite(path, filepath.Dir(path), false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, store)
	db := store.(interface{ DB() *sql.DB }).DB()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='design_operator_overrides'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("additive migration did not install its table: %d, %v", count, err)
	}
	backups, err := filepath.Glob(path + ".pre-migration-*.backup")
	if err != nil || len(backups) != 1 || !strings.HasPrefix(backups[0], path+".pre-migration-v76-") {
		t.Fatalf("expected one v76 backup, got %v, %v", backups, err)
	}
}

func TestOpenSQLiteMigrationBackupSkipsPreservingAndCurrentPaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sdlc.db")
	// Every older schema crosses the v85 rebuild. Exercise a preserving
	// migration by leaving only the plugin ledger to install on first open.
	source := migrationBackupFixture(t, path, sqlite.SchemaVersion, false)
	if _, err := source.Exec("DROP TABLE _weft_plugin_weft_local_migrations"); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		store, err := OpenSQLite(path, filepath.Dir(path), false)
		if err != nil {
			t.Fatal(err)
		}
		assertLedger(t, store.(interface{ DB() *sql.DB }).DB())
		closeStore(t, store)
	}
	backups, err := filepath.Glob(path + ".pre-migration-*.backup")
	if err != nil || len(backups) != 0 {
		t.Fatalf("unexpected backup on preserving/current open: %v, %v", backups, err)
	}
}

func TestOpenSQLiteMigrationBackupSerializesConcurrentOpeners(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sdlc.db")
	live := migrationBackupFixture(t, path, 39, true)
	published := make(chan struct{})
	resume := make(chan struct{})
	ctx := plugin.WithProgress(t.Context(), func(string) {
		close(published)
		<-resume
	})
	first := make(chan error, 1)
	second := make(chan error, 1)
	open := func(ctx context.Context, done chan<- error) {
		store, err := OpenSQLiteContext(ctx, path, filepath.Dir(path), false)
		if err == nil {
			err = store.Close()
		}
		done <- err
	}
	go open(ctx, first)
	select {
	case <-published:
	case err := <-first:
		t.Fatalf("first opener returned before backup: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("backup was not published")
	}
	go open(t.Context(), second)
	_, writeErr := live.Exec("UPDATE quests SET name='intervening write' WHERE id='q1'")
	close(resume)
	if !sqliteguard.IsContention(writeErr) {
		t.Errorf("competing writer was not fenced: %v", writeErr)
	}
	for _, done := range []<-chan error{first, second} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("opener did not release its writer")
		}
	}
	backups, err := filepath.Glob(path + ".pre-migration-*.backup")
	if err != nil || len(backups) != 1 {
		t.Fatalf("competing openers produced backups %v: %v", backups, err)
	}
}

func TestOpenSQLiteMigrationBackupRefusesMissingInstalledOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sdlc.db")
	live := migrationBackupFixture(t, path, 39, false)
	if _, err := live.Exec("DROP TABLE decision_migration_control"); err != nil {
		t.Fatal(err)
	}
	var marker string
	if err := live.QueryRow("SELECT value FROM _weft_meta WHERE key='decision_migration_installed'").Scan(&marker); err != nil || marker != "1" {
		t.Fatalf("fixture lost the installed-owner marker: %q, %v", marker, err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenSQLite(path, filepath.Dir(path), false)
	var blocked *sqliteguard.MaintenanceError
	if store != nil || !errors.As(err, &blocked) {
		t.Fatalf("missing installed owner accepted: %v, %v", store, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatalf("owner refusal changed the database: %v", err)
	}
	backups, err := filepath.Glob(path + ".pre-migration-*.backup")
	if err != nil || len(backups) != 0 {
		t.Fatalf("owner refusal produced backup %v: %v", backups, err)
	}
}

func TestMigrationBackupOfflineRestore(t *testing.T) {
	dir := t.TempDir()
	const databaseName = "sdlc.db"
	path := filepath.Join(dir, databaseName)
	source := migrationBackupFixture(t, path, 39, true)
	store, err := OpenSQLite(path, filepath.Dir(path), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(path + ".pre-migration-v39-*.backup")
	if err != nil || len(backups) != 1 {
		t.Fatalf("restore fixture backups %v: %v", backups, err)
	}
	backup, err := os.ReadFile(backups[0])
	if err != nil {
		t.Fatal(err)
	}
	recovery := filepath.Join(filepath.Dir(path), "recovery")
	if err := os.Mkdir(recovery, 0700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		err := os.Rename(path+suffix, filepath.Join(recovery, filepath.Base(path)+suffix))
		if err != nil && (suffix == "" || !errors.Is(err, os.ErrNotExist)) {
			t.Fatal(err)
		}
	}
	fixtureRoot, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixtureRoot.Close() })
	if err := fixtureRoot.WriteFile(databaseName, backup, 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	for _, check := range []struct{ query, want string }{
		{"PRAGMA integrity_check", "ok"},
		{"SELECT value FROM _weft_meta WHERE key='schema_version'", "39"},
		{"SELECT group_concat(id, ',') FROM (SELECT id FROM quests ORDER BY id)", "q1,q2"},
		{"SELECT quest_id FROM strands WHERE id='s1'", "q1"},
		{"SELECT quest_id FROM quest_journal WHERE id='j1'", "q1"},
	} {
		var got string
		if err := restored.QueryRow(check.query).Scan(&got); err != nil || got != check.want {
			t.Errorf("restored query %s = %q, %v; want %q", check.query, got, err, check.want)
		}
	}
	if kept, err := os.ReadFile(backups[0]); err != nil || sha256.Sum256(kept) != sha256.Sum256(backup) {
		t.Fatalf("restore changed the original backup: %v", err)
	}
	moved, err := sql.Open("sqlite", "file:"+filepath.Join(recovery, filepath.Base(path))+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = moved.Close() })
	var current int
	if err := moved.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&current); err != nil || current != sqlite.SchemaVersion {
		t.Fatalf("moved database version = %d, %v", current, err)
	}
}
