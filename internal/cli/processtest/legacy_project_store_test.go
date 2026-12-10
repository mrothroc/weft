package processtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/maintenancetest"
)

const legacyStoreRemedy = "weft quest-migrate --project-store --dry-run"

func legacyProjectFixture(t *testing.T, configuration bool) (cwd, home, state, canonical, source string) {
	t.Helper()
	f := newLegacyArchiveFixture(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(f.project))
	if !configuration {
		if err := os.Remove(filepath.Join(f.state, "config.json")); err != nil {
			t.Fatal(err)
		}
	}
	return f.project, f.home, f.state, f.canonical, f.legacy
}

func historicalLegacyFixture(t *testing.T, source string) *sql.DB {
	t.Helper()
	schema, err := os.ReadFile("testdata/legacy_project_v39.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := openLegacyTestDB(t, "file:"+source)
	legacyExec(t, db, string(schema))
	return db
}

func openLegacyTestDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func legacyExec(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

func legacyText(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	var value string
	if err := db.QueryRow(query).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func addLegacyProject(t *testing.T, db *sql.DB) {
	t.Helper()
	legacyExec(t, db, `INSERT INTO projects (id, name, created_at, updated_at)
VALUES ('project-old', 'Legacy project', '2025-01-01T00:00:00.000000000Z', '2025-01-01T00:00:00.000000000Z')`)
}

func addLegacyQuests(t *testing.T, db *sql.DB) {
	t.Helper()
	legacyExec(t, db, `
INSERT INTO quests (id, name, created_at, updated_at) VALUES
('q1', 'Legacy quest', '2025-01-01T00:00:00.000000000Z', '2025-01-01T00:00:00.000000000Z');
INSERT INTO quests (id, name, parent_quest_id, created_at, updated_at) VALUES
('orphan', 'Orphan quest', 'missing', '2025-01-01T00:00:00.000000000Z', '2025-01-01T00:00:00.000000000Z');
INSERT INTO strands (id, quest_id, name, created_at, updated_at) VALUES
('s1', 'q1', 'Legacy strand', '2025-01-01T00:00:00.000000000Z', '2025-01-01T00:00:00.000000000Z');
INSERT INTO quest_journal (id, quest_id, strand_id, event_type, created_at) VALUES
('j1', 'q1', 's1', 'quest_side', '2025-01-01T00:00:00.000000000Z');
`)
}

func TestLegacyProjectStoreRefusal(t *testing.T) {
	for _, scenario := range []string{"absent", "absent-no-config", "empty", "newer", "wal-only"} {
		t.Run(scenario, func(t *testing.T) {
			cwd, home, _, canonical, source := legacyProjectFixture(t, scenario != "absent-no-config")
			if scenario == "empty" || scenario == "newer" {
				if status, output := runStoreCommand(t, cwd, home, "projects", "create", "--name", "Newer project"); status != 0 {
					t.Fatalf("seed canonical: exit=%d %s", status, output)
				}
				if scenario == "empty" {
					db := openLegacyTestDB(t, "file:"+canonical)
					legacyExec(t, db, "DELETE FROM projects")
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
				}
			}
			db := historicalLegacyFixture(t, source)
			if scenario == "wal-only" {
				legacyExec(t, db, "PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0")
				addLegacyQuests(t, db)
				immutable := openLegacyTestDB(t, "file:"+source+"?mode=ro&immutable=1")
				if got := legacyText(t, immutable, "SELECT count(*) FROM quests"); got != "0" {
					t.Fatalf("fixture row already visible outside WAL: %s", got)
				}
			} else {
				addLegacyProject(t, db)
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			before := storeSnapshots(t, canonical)
			for _, args := range [][]string{{"projects", "list", "--json"}, {"projects", "create", "--name", "Wrong store"}} {
				status, output := runStoreCommand(t, cwd, home, args...)
				if status == 0 || !strings.Contains(output, legacyStoreRemedy) ||
					!strings.Contains(output, source) || !strings.Contains(output, canonical) {
					t.Errorf("%v exit=%d missing typed refusal guidance: %s", args, status, output)
				}
			}
			if changes := changedStoreFiles(before, storeSnapshots(t, canonical)); len(changes) > 0 {
				t.Errorf("canonical store changed: %v", changes)
			}
		})
	}
}

func TestLegacyProjectStoreMCPFirstUse(t *testing.T) {
	cwd, home, _, canonical, source := legacyProjectFixture(t, true)
	db := historicalLegacyFixture(t, source)
	addLegacyQuests(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	session := startStoreMCP(t, storeCommand(t, cwd, home, "mcp"))
	result := session.rpc(t, "tools/call", map[string]any{"name": "projects", "arguments": map[string]string{"action": "list"}})
	if !bytes.Contains(result, []byte("legacy_store_migration_required")) ||
		!bytes.Contains(result, []byte(source)) || !bytes.Contains(result, []byte(canonical)) {
		t.Errorf("MCP did not report the structured first-use refusal: %s", result)
	}
	if files := storeFiles(t, canonical); len(files) != 0 {
		t.Errorf("first use created a canonical file: %v", files)
	}
}

type projectMigrationResult struct {
	Status  string `json:"status"`
	Backup  string `json:"backup_db"`
	Report  string `json:"report_path"`
	Archive string `json:"archive_dir"`
	Error   struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
	} `json:"error"`
}

func runLegacyProjectMigration(t *testing.T, cwd, home string, args ...string) (int, projectMigrationResult) {
	t.Helper()
	cmd := storeCommand(t, cwd, home, append([]string{"quest-migrate", "--project-store", "--json"}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	var result projectMigrationResult
	decoder := json.NewDecoder(&stdout)
	if err := decoder.Decode(&result); err != nil {
		t.Fatalf("exit=%d invalid JSON: %v, stdout=%s stderr=%s", cmd.ProcessState.ExitCode(), err, stdout.String(), stderr.String())
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("stdout must contain one object: %v %s", err, extra)
	}
	return cmd.ProcessState.ExitCode(), result
}

func TestLegacyProjectStoreMigration(t *testing.T) {
	cwd, home, state, canonical, source := legacyProjectFixture(t, true)
	db := historicalLegacyFixture(t, source)
	addLegacyQuests(t, db)
	legacyExec(t, db, "PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0")
	addLegacyProject(t, db)
	immutable := openLegacyTestDB(t, "file:"+source+"?mode=ro&immutable=1")
	if got := legacyText(t, immutable, "SELECT count(*) FROM projects"); got != "0" {
		t.Fatal("project row must be committed only in WAL before apply")
	}
	if code, result := runLegacyProjectMigration(t, cwd, home, "--dry-run"); code != 0 || result.Status != "ready" {
		t.Errorf("WAL preview exit=%d result=%+v", code, result)
	}
	if code, result := runLegacyProjectMigration(t, cwd, home); code != 0 || result.Status != "migrated" {
		t.Fatalf("apply exit=%d result=%+v", code, result)
	} else {
		for _, filename := range []string{result.Backup, canonical} {
			snapshot := openLegacyTestDB(t, "file:"+filename+"?mode=ro&immutable=1")
			if got := legacyText(t, snapshot, "SELECT name FROM projects WHERE id='project-old'"); got != "Legacy project" {
				t.Errorf("missing WAL row in %s: %s", filename, got)
			}
		}
		if content, err := os.ReadFile(result.Report); err != nil || !bytes.Contains(content, []byte("orphan")) {
			t.Errorf("orphan report %s: %s %v", result.Report, content, err)
		}
		if _, err := os.Stat(filepath.Join(result.Archive, "weft.db")); err != nil {
			t.Errorf("archive legacy main: %v", err)
		}
	}
	if _, err := os.Lstat(source); !os.IsNotExist(err) {
		t.Errorf("legacy pathname retained: %v", err)
	}
	quest := openLegacyTestDB(t, "file:"+filepath.Join(state, "quest.db")+"?mode=ro")
	if got := legacyText(t, quest, "SELECT created_at FROM quest_journal WHERE id='j1' AND quest_id='q1' AND strand_id='s1'"); got != "2025-01-01T00:00:00.000000000Z" {
		t.Errorf("unexpected journal timestamp: %s", got)
	}
	if code, output := runStoreCommand(t, cwd, home, "projects", "list", "--json"); code != 0 || !strings.Contains(output, "Legacy project") {
		t.Errorf("read installed legacy project: exit=%d %s", code, output)
	}
	if code, result := runLegacyProjectMigration(t, cwd, home); code != 0 || result.Status != "no_legacy_store" {
		t.Errorf("retry exit=%d result=%+v", code, result)
	}
}

func TestLegacyProjectStoreBackupFailure(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("backup failure requires a user constrained by directory modes")
	}
	cwd, home, state, canonical, source := legacyProjectFixture(t, true)
	db := historicalLegacyFixture(t, source)
	addLegacyProject(t, db)
	addLegacyQuests(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if code, result := runLegacyProjectMigration(t, cwd, home, "--dry-run"); code != 0 || result.Status != "ready" {
		t.Fatalf("preview exit=%d result=%+v", code, result)
	}
	lock := filepath.Join(state, "project-store.lock")
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("preview created the project lock: %v", err)
	}
	before := storeSnapshots(t, source)
	if err := os.Chmod(state, 0500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(state, 0700) }()
	if code, result := runLegacyProjectMigration(t, cwd, home); code != 1 || result.Status != "failed" ||
		result.Error.Kind != "migration_backup_failed" || !strings.Contains(result.Error.Message, filepath.Base(lock)) {
		t.Errorf("backup fault exit=%d result=%+v", code, result)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Errorf("failed cutover created the project lock: %v", err)
	}
	if changes := changedStoreFiles(before, storeSnapshots(t, source)); len(changes) > 0 {
		t.Errorf("legacy store changed after backup failure: %v", changes)
	}
	if files := append(storeFiles(t, canonical), storeFiles(t, filepath.Join(state, "quest.db"))...); len(files) > 0 {
		t.Errorf("cutover created files after backup failure: %v", files)
	}
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	if code, result := runLegacyProjectMigration(t, cwd, home); code != 0 || result.Status != "migrated" {
		t.Errorf("retry after backup fault exit=%d result=%+v", code, result)
	}
}

func TestLegacyProjectStoreExplicitSelection(t *testing.T) {
	cwd, home, _, canonical, source := legacyProjectFixture(t, true)
	if code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "Explicit data"); code != 0 {
		t.Fatalf("create canonical: exit=%d %s", code, out)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(canonical+suffix, source+suffix); err != nil && (suffix == "" || !os.IsNotExist(err)) {
			t.Fatal(err)
		}
	}
	for _, explicitFlag := range []bool{true, false} {
		args := []string{"projects", "list", "--json"}
		if explicitFlag {
			args = append(args, "--db", source)
		}
		cmd := storeCommand(t, cwd, home, args...)
		if !explicitFlag {
			cmd.Env = append(cmd.Env, "WEFT_DB="+source)
		}
		if code, out := runStoreChild(t, cmd); code != 0 || !strings.Contains(out, "Explicit data") {
			t.Errorf("explicit selection flag=%t exit=%d %s", explicitFlag, code, out)
		}
	}
	if files := storeFiles(t, canonical); len(files) != 0 {
		t.Errorf("explicit access created canonical files: %v", files)
	}
}

func TestLegacyProjectStoreHistoricalUpgradeControl(t *testing.T) {
	cwd, home, _, _, source := legacyProjectFixture(t, true)
	db := historicalLegacyFixture(t, source)
	addLegacyProject(t, db)
	addLegacyQuests(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := runStoreCommand(t, cwd, home, "projects", "list", "--db", source, "--json"); code != 0 || !strings.Contains(out, "Legacy project") {
		t.Errorf("explicit v39 upgrade exit=%d %s", code, out)
	}
}

func TestLegacyProjectStoreOccupiedTarget(t *testing.T) {
	cwd, home, state, canonical, source := legacyProjectFixture(t, true)
	if code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "Keep newer"); code != 0 {
		t.Fatalf("seed destination: exit=%d %s", code, out)
	}
	db := historicalLegacyFixture(t, source)
	addLegacyProject(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before := storeSnapshots(t, canonical)
	for _, args := range [][]string{{"--dry-run"}, {}} {
		if code, result := runLegacyProjectMigration(t, cwd, home, args...); code != 2 || result.Error.Kind != "destination_occupied" {
			t.Errorf("target refusal exit=%d result=%+v", code, result)
		}
	}
	if changed := changedStoreFiles(before, storeSnapshots(t, canonical)); len(changed) != 0 {
		t.Fatalf("occupied target changed: %v", changed)
	}
	parked := filepath.Join(state, "parked")
	if err := os.Mkdir(parked, 0700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Rename(canonical+suffix, filepath.Join(parked, "sdlc.db"+suffix)); err != nil && (suffix == "" || !os.IsNotExist(err)) {
			t.Fatal(err)
		}
	}
	beforePreview, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	if code, result := runLegacyProjectMigration(t, cwd, home, "--dry-run"); code != 0 || result.Status != "ready" {
		t.Fatalf("preview exit=%d result=%+v", code, result)
	}
	afterPreview, err := os.ReadDir(state)
	if err != nil || len(beforePreview) != len(afterPreview) {
		t.Fatalf("preview changed the project file inventory: %v -> %v, %v", beforePreview, afterPreview, err)
	}
	if code, result := runLegacyProjectMigration(t, cwd, home); code != 0 || result.Status != "migrated" {
		t.Fatalf("apply exit=%d result=%+v", code, result)
	}
	if files := storeFiles(t, filepath.Join(state, "quest.db")); len(files) != 0 {
		t.Errorf("created an empty quest store: %v", files)
	}
	if code, out := runStoreCommand(t, cwd, home, "projects", "list", "--json"); code != 0 || !strings.Contains(out, "Legacy project") {
		t.Errorf("normal canonical reopen exit=%d %s", code, out)
	}
	if code, result := runLegacyProjectMigration(t, cwd, home); code != 0 || result.Status != "no_legacy_store" {
		t.Errorf("rerun exit=%d result=%+v", code, result)
	}
}

func TestLegacyProjectStoreMaintenanceIntent(t *testing.T) {
	cwd, home, state, canonical, source := legacyProjectFixture(t, true)
	db := historicalLegacyFixture(t, source)
	addLegacyProject(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := storeCommand(t, cwd, home, "quest-migrate", "--project-store", "--json")
	for _, env := range cmd.Env {
		if dir, match := strings.CutPrefix(env, "WEFT_RUNTIME_DIR="); match {
			t.Setenv("WEFT_RUNTIME_DIR", dir)
		}
	}
	maintenancetest.PublishIntent(t, filepath.Dir(state))
	before := storeSnapshots(t, source)
	if code, out := runStoreChild(t, cmd); code == 0 || !strings.Contains(out, "intent") {
		t.Errorf("intent did not prevent startup: exit=%d %s", code, out)
	}
	if changes := changedStoreFiles(before, storeSnapshots(t, source)); len(changes) != 0 {
		t.Errorf("startup refusal changed the source: %v", changes)
	}
	if files := storeFiles(t, canonical); len(files) != 0 {
		t.Errorf("startup refusal materialized sdlc.db: %v", files)
	}
}

func TestLegacyProjectStoreStandaloneCompatibility(t *testing.T) {
	cwd, home, state, canonical, source := legacyProjectFixture(t, true)
	db := historicalLegacyFixture(t, source)
	addLegacyQuests(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := runStoreCommand(t, cwd, home, "quest-migrate", "--help"); code != 0 || !strings.Contains(out, "--source") || !strings.Contains(out, "--report") {
		t.Fatalf("standalone quest flags disappeared: exit=%d %s", code, out)
	}
	backup, report := filepath.Join(state, "original.backup"), filepath.Join(state, "original.json")
	if code, out := runStoreCommand(t, cwd, home, "quest-migrate", "--source", source, "--backup", backup, "--report", report); code != 0 ||
		!strings.Contains(out, "Cutover complete:") || !strings.Contains(out, backup) || !strings.Contains(out, report) {
		t.Errorf("standalone quest cutover changed: exit=%d %s", code, out)
	}
	if files := storeFiles(t, canonical); len(files) != 0 {
		t.Errorf("standalone quest cutover materialized sdlc.db: %v", files)
	}
}

func TestLegacyProjectStoreUnrelatedOrEmptySibling(t *testing.T) {
	for _, scenario := range []string{"foreign", "zero-length"} {
		t.Run(scenario, func(t *testing.T) {
			cwd, home, _, _, source := legacyProjectFixture(t, true)
			if scenario == "foreign" {
				foreign := openLegacyTestDB(t, "file:"+source)
				legacyExec(t, foreign, "CREATE TABLE personal_entries (id INTEGER); INSERT INTO personal_entries VALUES (1)")
				if err := foreign.Close(); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(source, nil, 0600); err != nil {
				t.Fatal(err)
			}
			before := storeSnapshots(t, source)
			if code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "Canonical project"); code != 0 {
				t.Errorf("unrelated sibling blocked canonical write: exit=%d %s", code, out)
			}
			if changes := changedStoreFiles(before, storeSnapshots(t, source)); len(changes) != 0 {
				t.Errorf("unrelated sibling was changed: %v", changes)
			}
		})
	}
}
