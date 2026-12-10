package runtime

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// breakSDLCTaskQueueMigration corrupts the weft-local SDLC store at dbPath so
// that its NEXT open trips the task_queue migration walk into a hard failure.
//
// It stamps _weft_meta.schema_version to a value BELOW the lowest registered
// migration step (migrationSteps starts at from=13; see
// plugins/weft-local/internal/storage/sqlite/schema_migrations.go). On the next
// store open, verifySchemaVersion -> migrateSchema(12) -> lookupMigrationStep(12)
// returns !ok, yielding a SchemaVersionMismatchError. That is a faithful stand-in
// for the ORIGINAL DEFECT this release fixes: a task_queue (SDLC) schema
// migration — e.g. the real v26->v27 project_root add on task_queue — failing
// mid-open. Before storage bounded contexts, quest lived inside this same
// monolithic store, so this failure would crash `weft quest` too.
//
// Only the SDLC store file is touched; the sibling .weft/quest.db is left
// pristine. Any subsequent SDLC storage command must fail, while `weft quest`
// (served by CORE from quest.db) must remain unaffected.
func breakSDLCTaskQueueMigration(t *testing.T, dbPath string) {
	t.Helper()
	// Bare opener is safe here: every subprocess in the caller's path
	// (seedHealthyDB's `projects create` and the `quest new` runCLI) is
	// synchronous and has already exited, so no live process holds sdlc.db. The
	// busy_timeout below is kept only as defence against a WAL lock lingering
	// from that seeding subprocess's close.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sdlc db for corruption: %v", err)
	}
	defer func() { _ = db.Close() }()
	// A short busy timeout keeps this metadata UPDATE robust against a rare WAL
	// lock lingering from the seeding subprocess's close.
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatalf("setting busy_timeout on sdlc db: %v", err)
	}

	// Sanity: the seeded store must actually be the migrated current-shape store
	// before we downgrade its stamp, so the corruption is meaningful.
	var have string
	if err := db.QueryRow(
		`SELECT value FROM _weft_meta WHERE key = 'schema_version'`,
	).Scan(&have); err != nil {
		t.Fatalf("reading seeded schema_version (is this a weft-local SDLC store?): %v", err)
	}
	if have == "12" {
		t.Fatalf("precondition failed: seeded schema_version is already 12; corruption would be a no-op")
	}

	// 12 sits below migrationSteps[0].from (13, see
	// plugins/weft-local/internal/storage/sqlite/schema_migrations.go), so the
	// migration walk cannot find a step for it and returns
	// SchemaVersionMismatchError. If the migration history ever gains a step
	// below 13, bump this to one-less-than the new floor.
	if _, err := db.Exec(
		`UPDATE _weft_meta SET value = '12' WHERE key = 'schema_version'`,
	); err != nil {
		t.Fatalf("stamping unmigratable schema_version: %v", err)
	}
}

// TestQuestSDLCIsolation_TaskQueueMigrationFailureCannotAffectQuest is the
// regression proof for the storage-bounded-contexts release: a failure in the
// weft-local SDLC task_queue migration path STRUCTURALLY cannot break quest,
// because quest is now served by CORE from a separate .weft/quest.db that has
// its own open path independent of the SDLC store's open/migrate path.
//
// The test:
//  1. Seeds a healthy, migrated SDLC store at WEFT_DB and creates a quest,
//     materializing quest.db BESIDE it (resolveCoreQuestDBPath keys off the
//     effective DB directory — see internal/app/app_quest_core.go).
//  2. Corrupts ONLY the SDLC store so its next open fails the task_queue
//     migration walk (SchemaVersionMismatchError).
//  3. Asserts an SDLC storage command (`projects list`) now FAILS — proving the
//     SDLC migration path is genuinely broken.
//  4. Asserts `weft quest status` STILL succeeds and returns the seeded quest —
//     proving the bounded-context isolation.
//
// This exercises the REAL isolation end-to-end via subprocess `weft`
// invocations: the SDLC store open (WEFT_DB=.../test.db) and the quest store
// open (.../quest.db) are distinct file+migration paths.
func TestQuestSDLCIsolation_TaskQueueMigrationFailureCannotAffectQuest(t *testing.T) {
	// This test pins the storage-bounded-contexts invariant: an SDLC task_queue
	// migration failure STRUCTURALLY cannot break `weft quest`. Two independent
	// mechanisms deliver it, both now in place:
	//   1. DATA isolation — quest lives in a separate .weft/quest.db opened by an
	//      independent path (internal/quest/store.go), not the SDLC store.
	//   2. BOOT isolation — the `quest` command boots the App with
	//      requireStorageReady=false (internal/cli/root.go commandRequiresStorageReady),
	//      so NewWithContext SKIPS probeStorageReadiness. That probe's ping is
	//      what forced the SDLC store open+migrate at boot; skipping it means a
	//      broken SDLC task_queue migration no longer fails `weft quest` boot,
	//      and a quest-only run does not materialize the SDLC store. Quest stays
	//      served THROUGH the App (not skipAppInit), so the cloud quest mirror is
	//      preserved. See docs/plans/2026-07-01-storage-bounded-contexts.md.

	// WEFT_DB points at the SDLC store; quest.db lands in the same directory.
	db := e2eutil.TestDB(t)
	questTitle := "isolation regression quest"

	// 1. Seed a healthy SDLC store (creates + migrates test.db to current shape).
	seedHealthyDB(t, db)

	// Create a quest so quest.db exists and holds durable state to read back.
	stdout, stderr, err := e2eutil.RunCLI(t, db, "quest", "new", "--title", questTitle)
	if err != nil {
		t.Fatalf("quest new failed: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if !strings.Contains(stdout, questTitle) {
		t.Fatalf("quest new output should contain the title, got: %q", stdout)
	}

	// Confirm quest.db was materialized beside the SDLC store, not commingled.
	questDB := filepath.Join(filepath.Dir(db), "quest.db")
	if _, statErr := os.Stat(questDB); statErr != nil {
		t.Fatalf("expected a separate quest store at %s; bounded-context isolation missing: %v", questDB, statErr)
	}

	// 2. Break ONLY the SDLC store's task_queue migration path.
	breakSDLCTaskQueueMigration(t, db)

	// 3. An SDLC storage command must now fail: the SDLC store cannot open.
	//    (If this ever passes, the corruption is not exercising the migrate
	//    path and the test below would be meaningless — fail loudly.)
	if _, sdlcStderr, sdlcErr := e2eutil.RunCLI(t, db, "projects", "list"); sdlcErr == nil {
		t.Fatalf("SDLC command `projects list` unexpectedly succeeded against a broken SDLC store; "+
			"corruption did not take effect (stderr: %s)", sdlcStderr)
	}

	// 4. THE REGRESSION: quest status must STILL succeed, served from quest.db,
	//    despite the SDLC store being unopenable. If this fails, the isolation is
	//    incomplete and quest is still coupled to the SDLC migration path — a real
	//    defect, not a test problem.
	stdout, stderr, err = e2eutil.RunCLI(t, db, "quest", "status")
	if err != nil {
		t.Fatalf("REGRESSION: `weft quest status` failed while the SDLC task_queue "+
			"migration path was broken — quest is NOT isolated from the SDLC store.\n"+
			"stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if !strings.Contains(stdout, questTitle) {
		t.Fatalf("REGRESSION: quest status did not return the seeded quest %q from quest.db "+
			"while the SDLC store was broken; got: %q", questTitle, stdout)
	}
	// The active quest must not be reported as in-lobby.
	if !strings.Contains(stdout, `"in_lobby":false`) {
		t.Fatalf("quest status should report an active quest (in_lobby:false), got: %q", stdout)
	}
}

// TestQuestOnlyRun_MaterializesOnlyQuestDB pins the design success criterion "a
// quest-only run creates only quest.db — no sdlc.db materialized". It runs ONLY
// quest commands against a FRESH WEFT_DB (never seeding or invoking any SDLC
// command), then asserts the SDLC/project store file (the WEFT_DB path) and its
// WAL/SHM sidecars were never created, while quest.db WAS.
//
// This is the direct proof that quest boot no longer forces the SDLC store open:
// the boot-time storage-readiness probe (whose ping opened the SDLC store) is
// skipped for quest via requireStorageReady=false, so a quest-only invocation
// touches only the core quest store.
func TestQuestOnlyRun_MaterializesOnlyQuestDB(t *testing.T) {
	// A fresh WEFT_DB path that does NOT yet exist — this is the SDLC/project
	// store path. quest.db resolves as a sibling in the same directory.
	sdlcDB := e2eutil.TestDB(t)
	dir := filepath.Dir(sdlcDB)
	questDB := filepath.Join(dir, "quest.db")

	// Run ONLY quest commands. No projects/tasks/releases/etc. ever.
	questTitle := "quest only materialization"
	stdout, stderr, err := e2eutil.RunCLI(t, sdlcDB, "quest", "new", "--title", questTitle)
	if err != nil {
		t.Fatalf("quest new failed: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if _, _, err := e2eutil.RunCLI(t, sdlcDB, "quest", "status"); err != nil {
		t.Fatalf("quest status failed on a quest-only run: %v", err)
	}

	// quest.db MUST have been materialized.
	if _, statErr := os.Stat(questDB); statErr != nil {
		t.Fatalf("expected quest.db to be materialized at %s on a quest-only run: %v", questDB, statErr)
	}

	// The SDLC/project store (WEFT_DB path) and its sidecars must NOT exist — the
	// quest-only boot must not have opened/migrated the SDLC store.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := sdlcDB + suffix
		if _, statErr := os.Stat(p); statErr == nil {
			t.Fatalf("quest-only run materialized the SDLC store file %s; "+
				"quest boot is still coupled to the SDLC store (it must not open sdlc.db)", p)
		} else if !os.IsNotExist(statErr) {
			t.Fatalf("unexpected error stat-ing %s: %v", p, statErr)
		}
	}

	// Defense in depth: no *.db in the directory other than quest.db (and its
	// sidecars). Catches an SDLC store materialized under an unexpected name.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading WEFT_DB dir %s: %v", dir, err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "quest.db") {
			continue // quest.db + its -wal/-shm sidecars are expected
		}
		if strings.HasSuffix(name, ".db") || strings.Contains(name, ".db-") {
			t.Fatalf("quest-only run left an unexpected store file %q in %s "+
				"(only quest.db and its sidecars should exist)", name, dir)
		}
	}
}
