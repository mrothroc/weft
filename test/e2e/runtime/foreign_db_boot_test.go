package runtime

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// bootErrorLine is the error-level boot log the host emits when a stdio plugin
// fails to start at boot. The whole point of the lazy store-init fix is that a
// foreign/incompatible local weft.db must NOT trigger this for weft-local,
// because the store is not opened until a storage call actually needs it.
const bootErrorLine = "stdio plugin failed to start at boot"

// makeForeignDBAtPath turns an existing, healthy weft.db into one carrying the
// old-monolith task_status_log shape (old_status/new_status, no
// from_status/to_status) while leaving _weft_meta.schema_version untouched (so
// it still collides with the current SchemaVersion). This is the foreign /
// incompatible DB scenario the fix must handle gracefully.
func makeForeignDBAtPath(t *testing.T, dbPath string) {
	t.Helper()
	// Bare opener is safe here: the only subprocess in this path is seedHealthyDB's
	// synchronous runCLI (`weft projects create`), which has already run to
	// completion and been reaped before this helper is called — no live process
	// holds sdlc.db. It deliberately does NOT use openCapstoneDB: this helper
	// mutates the schema and needs PRAGMA foreign_keys=OFF (set below), which the
	// shared opener's contract does not provide.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("disabling FK: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE task_status_log`); err != nil {
		t.Fatalf("dropping task_status_log: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE task_status_log (
		id          TEXT PRIMARY KEY,
		task_id     TEXT NOT NULL,
		old_status  TEXT NOT NULL,
		new_status  TEXT NOT NULL,
		changed_by  TEXT NOT NULL,
		changed_at  TEXT NOT NULL,
		reason      TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		t.Fatalf("creating foreign task_status_log: %v", err)
	}
}

// seedHealthyDB runs a real storage command so the binary creates and migrates
// a current-shape weft.db at dbPath, then returns. The DB is closed by the
// child process before this returns.
func seedHealthyDB(t *testing.T, dbPath string) {
	t.Helper()
	if _, stderr, err := e2eutil.RunCLI(t, dbPath, "projects", "create", "--name", "Seed"); err != nil {
		t.Fatalf("seeding healthy DB failed: %v\nstderr: %s", err, stderr)
	}
}

// TestForeignDB_BootDoesNotEmitBootError is the host-boot integration proof for
// Bug A: running a command that does not touch storage against a project whose
// local weft.db is foreign/incompatible must NOT emit the error-level
// "stdio plugin failed to start at boot plugin=weft-local" line. With lazy
// store-init, the weft-local subprocess handshakes (serving the always-on
// gates/patterns components) without opening the foreign DB.
func TestForeignDB_BootDoesNotEmitBootError(t *testing.T) {
	db := e2eutil.TestDB(t)
	seedHealthyDB(t, db)
	makeForeignDBAtPath(t, db)

	// `version` does not route any storage call, so the lazy store is never
	// opened — boot must be clean.
	stdout, stderr, err := e2eutil.RunCLI(t, db, "version")
	if err != nil {
		t.Fatalf("version against a foreign DB failed: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "weft") {
		t.Errorf("version output should contain 'weft', got: %q", stdout)
	}

	if strings.Contains(stderr, bootErrorLine) && strings.Contains(stderr, "weft-local") {
		t.Errorf("boot emitted the error-level weft-local boot-failure line against a foreign DB:\nstderr: %s", stderr)
	}
}

// TestForeignDB_StorageCommandFailsWithClearMessage is the basic-mode proof for
// Bug B: a storage command against a foreign/incompatible local weft.db must
// FAIL with a clear, actionable incompatible-DB message naming the DB, NOT a
// raw "SQL logic error: table task_status_log has no column named from_status".
func TestForeignDB_StorageCommandFailsWithClearMessage(t *testing.T) {
	db := e2eutil.TestDB(t)
	seedHealthyDB(t, db)
	makeForeignDBAtPath(t, db)

	_, stderr, err := e2eutil.RunCLI(t, db, "projects", "list")
	if err == nil {
		t.Fatalf("projects list against a foreign DB should fail; stderr: %s", stderr)
	}

	// Raw SQLite internals must never leak to the operator.
	if strings.Contains(stderr, "has no column named from_status") {
		t.Errorf("error leaked the raw SQLite column error instead of a clear message:\nstderr: %s", stderr)
	}
	// Must be actionable: name the incompatibility.
	if !strings.Contains(stderr, "incompatible") && !strings.Contains(strings.ToLower(stderr), "older") {
		t.Errorf("error is not an actionable incompatible-DB message:\nstderr: %s", stderr)
	}
}
