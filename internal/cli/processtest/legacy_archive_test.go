package processtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/storepaths"
)

type legacyArchiveFixture struct {
	project, state, home string
	canonical, legacy    string
}

func newLegacyArchiveFixture(t *testing.T) legacyArchiveFixture {
	t.Helper()
	root := t.TempDir()
	// The CLI resolves its working directory before reporting store paths.
	// Keep the original spelling for the subprocess working directory.
	physicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	f := legacyArchiveFixture{
		project: filepath.Join(root, "project"),
		state:   filepath.Join(physicalRoot, "project", ".weft"),
		home:    filepath.Join(root, "home"),
	}
	for _, dir := range []string{f.state, f.home} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"project-root": "", "config.json": "{}"} {
		if err := os.WriteFile(filepath.Join(f.state, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.canonical = filepath.Join(f.state, "sdlc.db")
	f.legacy = filepath.Join(f.state, "weft.db")
	return f
}

func (f legacyArchiveFixture) command(t *testing.T, binary string, args ...string) (int, string, string) {
	t.Helper()
	var cmd *exec.Cmd
	if binary == "" {
		cmd = storeCommand(t, f.project, f.home, args...)
	} else {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd = exec.CommandContext(ctx, binary, args...) //nolint:gosec // Test operator explicitly supplies local historical binaries.
		cmd.Dir = f.project
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "WEFT_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "USERPROFILE=") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		runtimeDir := t.TempDir()
		if err := os.Chmod(runtimeDir, 0700); err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(cmd.Env, "HOME="+f.home, "USERPROFILE="+f.home, "WEFT_HOME="+filepath.Join(f.home, ".weft"),
			"WEFT_RUNTIME_DIR="+runtimeDir, "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(f.home, "bundle"), "WEFT_NO_KEYCHAIN=1")
	}
	// Each fixture is a standalone non-Git project, even when the test
	// scratch directory lives under a checkout.
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(f.project))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}

func (f legacyArchiveFixture) migration(t *testing.T, binary string, args ...string) (int, migrate.ProjectStoreResult) {
	t.Helper()
	code, stdout, stderr := f.command(t, binary, append([]string{"quest-migrate", "--project-store", "--json"}, args...)...)
	var result migrate.ProjectStoreResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("migration exit %d: %v\n%s\n%s", code, err, stdout, stderr)
	}
	return code, result
}

// captureLiveWAL copies the SQLite family before last-close checkpointing.
// Callers close the fixture writer before restoring the captured image.
func captureLiveWAL(t *testing.T, path string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		body, err := os.ReadFile(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		files[suffix] = body
	}
	if len(files["-wal"]) == 0 {
		t.Fatal("fixture requires a nonempty WAL")
	}
	return files
}

func restoreLegacyArchiveImage(t *testing.T, path string, files map[string][]byte) {
	t.Helper()
	for suffix, body := range files {
		if err := os.WriteFile(path+suffix, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

const currentArchiveTimestamp = "2026-12-08T21:04:00Z"

func seedLegacyArchiveFixture(t *testing.T, historical, candidate string) (map[string][]byte, map[string][]byte) {
	t.Helper()
	f := newLegacyArchiveFixture(t)
	seeder := candidate
	if historical != "" {
		seeder = historical
	}
	if code, stdout, stderr := f.command(t, seeder, "projects", "create", "--name", "Current archive project"); code != 0 {
		t.Fatalf("seed current project: exit %d\n%s\n%s", code, stdout, stderr)
	}
	stamp, err := time.Parse(time.RFC3339, currentArchiveTimestamp)
	if err != nil {
		t.Fatal(err)
	}
	storedStamp := timefmt.Format(stamp)
	db := openLegacyTestDB(t, f.canonical)
	legacyExec(t, db, `INSERT INTO releases (id, project_id, name, created_at, updated_at)
		SELECT 'current-release', id, 'Current archive release', created_at, updated_at FROM projects
		WHERE name='Current archive project'`)
	legacyExec(t, db, "PRAGMA journal_mode=WAL; PRAGMA wal_checkpoint(TRUNCATE); PRAGMA wal_autocheckpoint=0")
	legacyExec(t, db, `INSERT INTO tasks (id, project_id, release_id, title, created_at, updated_at)
		SELECT 'current-wal', project_id, id, 'Current WAL-only task', '`+storedStamp+`', '`+storedStamp+`'
		FROM releases WHERE id='current-release'`)
	canonical := captureLiveWAL(t, f.canonical)
	assertWALRowAbsentFromMain(t, f.canonical, "tasks", "current-wal")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = historicalLegacyFixture(t, f.legacy)
	addLegacyProject(t, db)
	legacyExec(t, db, "PRAGMA journal_mode=WAL; PRAGMA wal_checkpoint(TRUNCATE); PRAGMA wal_autocheckpoint=0")
	addLegacyQuests(t, db)
	legacy := captureLiveWAL(t, f.legacy)
	assertWALRowAbsentFromMain(t, f.legacy, "quests", "q1")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return canonical, legacy
}

func assertWALRowAbsentFromMain(t *testing.T, path, table, id string) {
	t.Helper()
	db := openLegacyTestDB(t, "file:"+path+"?mode=ro&immutable=1")
	if got := legacyText(t, db, "SELECT count(*) FROM "+table+" WHERE id='"+id+"'"); got != "0" {
		t.Fatalf("fixture row already visible outside WAL: %s", got)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyArchivePreservesLiveWAL(t *testing.T) {
	historical := os.Getenv("GO_WEFT_ARCHIVE_V010")
	baseline := os.Getenv("GO_WEFT_ARCHIVE_BASELINE")
	candidate := os.Getenv("GO_WEFT_ARCHIVE_CANDIDATE")
	canonical, legacy := seedLegacyArchiveFixture(t, historical, candidate)
	newFixture := func(t *testing.T) legacyArchiveFixture {
		t.Helper()
		f := newLegacyArchiveFixture(t)
		restoreLegacyArchiveImage(t, f.canonical, canonical)
		restoreLegacyArchiveImage(t, f.legacy, legacy)
		return f
	}
	if historical != "" {
		t.Run("v0.10.0", func(t *testing.T) {
			f := newFixture(t)
			assertArchiveCommand(t, f, historical, "0.10.0", "--version")
			t.Log("v0.10.0 tag commit c58a031f7cf2946029b5d0776e4d27d4b5f114a2")
			assertCurrentArchiveRows(t, f, historical)
		})
	}
	if baseline != "" {
		t.Run("incident baseline", func(t *testing.T) {
			f := newFixture(t)
			// The old preview could inspect the legacy store only after a
			// checkpoint. Leave the canonical WAL intact on this disposable copy.
			db := openLegacyTestDB(t, f.legacy)
			legacyExec(t, db, "PRAGMA wal_checkpoint(TRUNCATE)")
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := f.command(t, baseline, "projects", "list")
			if code == 0 || !strings.Contains(stderr, legacyStoreRemedy) {
				t.Fatalf("old startup did not reproduce refusal: exit %d %s", code, stderr)
			}
			code, result := f.migration(t, baseline, "--dry-run")
			if code != 2 || result.Error == nil || result.Error.Kind != "destination_occupied" ||
				!strings.Contains(result.Error.NextAction, "move sdlc.db") || result.PreviewID != "" {
				t.Fatalf("old preview did not reproduce unsafe advice: exit %d %+v", code, result.Error)
			}
			parked := filepath.Join(t.TempDir(), "sdlc.db")
			for suffix := range canonical {
				if err := os.Rename(f.canonical+suffix, parked+suffix); err != nil {
					t.Fatal(err)
				}
			}
			if code, result := f.migration(t, baseline); code != 0 || result.Status != "migrated" {
				t.Fatalf("old advice did not promote legacy: exit %d %+v", code, result)
			}
			assertArchiveCommand(t, f, baseline, "Legacy project", "projects", "list")
			db = openLegacyTestDB(t, "file:"+parked+"?mode=ro")
			if got := legacyText(t, db, "SELECT title FROM tasks WHERE id='current-wal'"); got != "Current WAL-only task" {
				t.Fatalf("parked store lost current work: %s", got)
			}
		})
	}

	f := newFixture(t)
	code, out, stderr := f.command(t, candidate, "projects", "list")
	if code == 0 || !strings.Contains(out+stderr, "--archive-legacy") || !strings.Contains(out+stderr, "cutover") {
		t.Fatalf("startup refusal omitted choices: exit %d\n%s\n%s", code, out, stderr)
	}
	beforeCanonical, beforeLegacy := storeSnapshots(t, f.canonical), storeSnapshots(t, f.legacy)
	quest := filepath.Join(f.state, "quest.db")
	beforeQuest := storeSnapshots(t, quest)
	code, preview := f.migration(t, candidate, "--dry-run")
	if code != 2 || preview.Error == nil || preview.Error.Kind != "destination_occupied" ||
		strings.Contains(preview.Error.NextAction, "move sdlc.db") || preview.PreviewID == "" {
		t.Fatalf("comparison exit %d: %+v error=%+v", code, preview, preview.Error)
	}
	assertComparisonRow(t, preview, f.canonical, "tasks", 1, currentArchiveTimestamp)
	assertComparisonRow(t, preview, f.legacy, "quests", 2, "2025-01-01T00:00:00Z")
	assertArchiveFilesUnchanged(t, f.canonical, beforeCanonical)
	assertArchiveFilesUnchanged(t, f.legacy, beforeLegacy)
	assertArchiveFilesUnchanged(t, quest, beforeQuest)

	wal := f.canonical + "-wal"
	changed := beforeCanonical[1].info.ModTime().Add(time.Second)
	if err := os.Chtimes(wal, changed, changed); err != nil {
		t.Fatal(err)
	}
	if code, stale := f.migration(t, candidate, "--archive-legacy", "--confirm-preview", preview.PreviewID); code != 2 || stale.Error == nil || stale.Error.Kind != "preview_mismatch" {
		t.Fatalf("stale confirmation exit %d: %+v", code, stale)
	}
	assertArchiveFilesUnchanged(t, f.legacy, beforeLegacy)
	beforeCanonical = storeSnapshots(t, f.canonical)
	if code, preview = f.migration(t, candidate, "--dry-run"); code != 2 || preview.PreviewID == "" {
		t.Fatalf("refresh confirmation exit %d: %+v", code, preview)
	}
	code, applied := f.migration(t, candidate, "--archive-legacy", "--confirm-preview", preview.PreviewID)
	if code != 0 || applied.Status != "archived" || applied.PendingPath != "" || applied.BackupDB != "" || applied.ReportPath != "" {
		t.Fatalf("archive exit %d: %+v error=%+v", code, applied, applied.Error)
	}
	assertArchiveFilesUnchanged(t, f.canonical, beforeCanonical)
	assertArchiveFilesUnchanged(t, quest, beforeQuest)
	if files := storeFiles(t, f.legacy); len(files) != 0 {
		t.Fatalf("legacy files remain: %v", files)
	}
	for _, dir := range []string{applied.ArchiveDir, applied.RecoveryDir} {
		for i, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			path := filepath.Join(dir, "weft.db"+suffix)
			got, err := os.ReadFile(path)
			if beforeLegacy[i].info == nil && errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || string(got) != beforeLegacy[i].body {
				t.Errorf("archive lost %s: %v", path, err)
			}
		}
	}
	copyPath := filepath.Join(t.TempDir(), "weft.db")
	archived := map[string][]byte{}
	for suffix := range legacy {
		body, err := os.ReadFile(filepath.Join(applied.RecoveryDir, "weft.db"+suffix))
		if err != nil {
			t.Fatal(err)
		}
		archived[suffix] = body
	}
	restoreLegacyArchiveImage(t, copyPath, archived)
	reader := openLegacyTestDB(t, "file:"+copyPath+"?mode=ro")
	if got := legacyText(t, reader, "PRAGMA integrity_check"); got != "ok" {
		t.Fatalf("legacy WAL recovery: %s", got)
	}
	if got := legacyText(t, reader, "SELECT name FROM quests WHERE id='q1'"); got != "Legacy quest" {
		t.Fatalf("missing legacy WAL-only row: %s", got)
	}
	if code, retry := f.migration(t, candidate, "--archive-legacy", "--confirm-preview", preview.PreviewID); code != 0 || retry.Status != "no_legacy_store" {
		t.Errorf("archive retry exit %d: %+v", code, retry)
	}
	assertCurrentArchiveRows(t, f, candidate)
}

func assertCurrentArchiveRows(t *testing.T, f legacyArchiveFixture, binary string) {
	t.Helper()
	assertArchiveCommand(t, f, binary, "Current archive project", "projects", "list")
	assertArchiveCommand(t, f, binary, "Current archive release", "releases", "list", "--all-projects")
	assertArchiveCommand(t, f, binary, "Current WAL-only task", "tasks", "list", "--all-projects")
}

func assertArchiveCommand(t *testing.T, f legacyArchiveFixture, binary, want string, args ...string) {
	t.Helper()
	if code, out, stderr := f.command(t, binary, args...); code != 0 || !strings.Contains(out, want) || want != "Legacy project" && strings.Contains(out, "Legacy project") {
		t.Fatalf("%v exit %d, want %q\n%s\n%s", args, code, want, out, stderr)
	}
}

func assertComparisonRow(t *testing.T, preview migrate.ProjectStoreResult, path, name string, count int64, updated string) {
	t.Helper()
	for _, store := range preview.Comparison {
		if store.Path == path {
			for _, table := range store.Tables {
				if table.Name == name && table.Count == count && table.Updated != nil && table.Updated.Format(time.RFC3339Nano) == updated {
					return
				}
			}
		}
	}
	t.Fatalf("comparison omitted %s %s count %d update %s: %+v", path, name, count, updated, preview.Comparison)
}

func assertArchiveFilesUnchanged(t *testing.T, path string, before []storeSnapshot) {
	t.Helper()
	if changed := changedStoreFiles(before, storeSnapshots(t, path)); len(changed) != 0 {
		t.Fatalf("database family %s changed: %v", path, changed)
	}
}

func TestLegacyProjectStoreArchiveLockFailure(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("lock creation failure requires a user constrained by directory modes")
	}
	canonical, legacy := seedLegacyArchiveFixture(t, "", "")
	f := newLegacyArchiveFixture(t)
	restoreLegacyArchiveImage(t, f.canonical, canonical)
	restoreLegacyArchiveImage(t, f.legacy, legacy)
	beforeCanonical, beforeLegacy := storeSnapshots(t, f.canonical), storeSnapshots(t, f.legacy)
	quest := filepath.Join(f.state, "quest.db")
	beforeQuest := storeSnapshots(t, quest)
	code, preview := f.migration(t, "", "--dry-run")
	if code != 2 || preview.PreviewID == "" {
		t.Fatalf("preview exit=%d result=%+v", code, preview)
	}
	lock := filepath.Join(f.state, "project-store.lock")
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview created the project lock: %v", err)
	}
	if err := os.Chmod(f.state, 0500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(f.state, 0700) }()
	args := []string{"--archive-legacy", "--confirm-preview", preview.PreviewID}
	code, failed := f.migration(t, "", args...)
	if code != 1 || failed.Status != "failed" || failed.Error == nil ||
		failed.Error.Kind != "migration_backup_failed" || !strings.Contains(failed.Error.Message, filepath.Base(lock)) {
		t.Errorf("archive lock failure exit=%d result=%+v error=%+v", code, failed, failed.Error)
	}
	if failed.RecoveryDir != "" || failed.ArchiveDir != "" || failed.PendingPath != "" {
		t.Errorf("archive lock failure reported file effects: %+v", failed)
	}
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("failed archive created the project lock: %v", err)
	}
	assertArchiveFilesUnchanged(t, f.canonical, beforeCanonical)
	assertArchiveFilesUnchanged(t, f.legacy, beforeLegacy)
	assertArchiveFilesUnchanged(t, quest, beforeQuest)
	if err := os.Chmod(f.state, 0700); err != nil {
		t.Fatal(err)
	}
	if code, retry := f.migration(t, "", args...); code != 0 || retry.Status != "archived" {
		t.Errorf("archive retry exit=%d result=%+v error=%+v", code, retry, retry.Error)
	}
}

func TestLegacyArchiveProviderRefusesProjectLockContention(t *testing.T) {
	candidate := os.Getenv("GO_WEFT_ARCHIVE_CANDIDATE")
	canonical, legacy := seedLegacyArchiveFixture(t, "", candidate)
	f := newLegacyArchiveFixture(t)
	restoreLegacyArchiveImage(t, f.canonical, canonical)
	restoreLegacyArchiveImage(t, f.legacy, legacy)
	beforeCanonical, beforeLegacy := storeSnapshots(t, f.canonical), storeSnapshots(t, f.legacy)
	_, preview := f.migration(t, candidate, "--dry-run")
	if preview.PreviewID == "" {
		t.Fatalf("fixture preview did not produce confirmation: %+v", preview.Error)
	}
	held, err := storepaths.LockProjectStore(f.state, false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	for _, args := range [][]string{{"--dry-run"}, {}, {"--archive-legacy", "--confirm-preview", preview.PreviewID}} {
		code, result := f.migration(t, candidate, args...)
		if code != 2 || result.Error == nil || result.Error.Kind != "project_store_busy" ||
			result.PreviewID != "" || len(result.Comparison) != 0 {
			t.Errorf("provider crossed the project lock with %v: exit %d %+v", args, code, result)
		}
	}
	code, stdout, stderr := f.command(t, candidate, "quest-migrate", "--project-store", "--dry-run")
	if code != 2 || strings.Contains(stdout, "confirmation ID") || !strings.Contains(stderr, "project store lock is busy") {
		t.Errorf("human preview crossed the project lock: exit %d %s %s", code, stdout, stderr)
	}
	code, stdout, stderr = f.command(t, candidate, "projects", "list")
	if code == 0 || !strings.Contains(stderr, "project-store.lock") || !strings.Contains(stderr, "2s") {
		t.Errorf("ordinary storage refusal omitted the lock path or wait bound: exit %d %s %s", code, stdout, stderr)
	}
	assertArchiveFilesUnchanged(t, f.canonical, beforeCanonical)
	assertArchiveFilesUnchanged(t, f.legacy, beforeLegacy)
}
