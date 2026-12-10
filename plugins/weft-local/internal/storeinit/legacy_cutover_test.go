package storeinit

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/quest/migrate"
)

func seedLegacyCutover(t *testing.T) migrate.ProjectStoreResult {
	t.Helper()
	root := t.TempDir()
	result := migrate.NewProjectStoreResult(root, false)
	if err := os.Mkdir(filepath.Dir(result.SourceDB), 0700); err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../../../../internal/cli/processtest/testdata/legacy_project_v39.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", result.SourceDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO quests (id, name, created_at, updated_at) VALUES
		('q1','The quest','2025-01-01T00:00:00.000000000Z','2025-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLegacyCutoverPublicationAndArchiveSyncErrors(t *testing.T) {
	for _, item := range []struct {
		stage, kind, message string
		legacyPresent        bool
	}{
		{"publish", "publish_durability_uncertain", "canonical link", true},
		{"archive", "legacy_archive_incomplete", "archival may be incomplete", false},
	} {
		t.Run(item.stage, func(t *testing.T) {
			result := seedLegacyCutover(t)
			injected := false
			runLegacyCutover(t.Context(), &result, func(stage string, dir *os.File) error {
				if stage == item.stage {
					injected = true
					return &os.PathError{Op: "sync", Path: dir.Name(), Err: syscall.EIO}
				}
				return dir.Sync()
			})
			if !injected || result.Status != "incomplete" || result.Error == nil ||
				result.Error.Kind != item.kind || !strings.Contains(result.Error.Message, item.message) ||
				!strings.Contains(result.Error.NextAction, "partial archival recovery") {
				t.Errorf("wrong fsync outcome: %+v, error=%+v", result, result.Error)
			}
			for _, file := range []string{result.BackupDB, result.SDLCDB, result.QuestDB} {
				if _, err := os.Stat(file); err != nil {
					t.Errorf("failed sync discarded %s: %v", file, err)
				}
			}
			if item.legacyPresent {
				if _, err := os.Stat(result.SourceDB); err != nil || result.ArchiveDir != "" {
					t.Errorf("archival ran after an unverified publish: %v, %+v", err, result)
				}
			} else {
				if _, err := os.Stat(filepath.Join(result.ArchiveDir, filepath.Base(result.SourceDB))); err != nil {
					t.Errorf("archived original unavailable: %v", err)
				}
				if _, err := os.Stat(result.SourceDB); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("old name was not retired: %v", err)
				}
			}
		})
	}
}

func TestLegacyCutoverQuestCommittedBeforeLink(t *testing.T) {
	result := seedLegacyCutover(t)
	observed := false
	runLegacyCutover(t.Context(), &result, func(stage string, dir *os.File) error {
		if stage == "publish" {
			observed = true
			db, err := sql.Open("sqlite", "file:"+result.QuestDB+"?mode=ro")
			if err != nil {
				return err
			}
			t.Cleanup(func() { _ = db.Close() })
			var name string
			if err := db.QueryRowContext(t.Context(), "SELECT name FROM quests WHERE id='q1'").Scan(&name); err != nil {
				t.Errorf("published sdlc.db before quest commit: %v", err)
			} else if name != "The quest" {
				t.Errorf("unexpected quest at publication: %s", name)
			}
		}
		return dir.Sync()
	})
	if !observed || result.Status != "migrated" {
		t.Errorf("cutover did not publish: %+v, error=%+v", result, result.Error)
	}
}

func TestLegacyCutoverPublicationConflictAndQuestReplay(t *testing.T) {
	result := seedLegacyCutover(t)
	project := filepath.Dir(filepath.Dir(result.SourceDB))
	other := []byte("competing canonical file")
	ctx := coreplugin.WithProgress(t.Context(), func(string) {
		if err := os.WriteFile(result.SDLCDB, other, 0600); err != nil {
			t.Fatal(err)
		}
	})
	result = RunLegacyCutover(ctx, project, false)
	if result.Error == nil || result.Error.Kind != "destination_occupied" || result.QuestStatus != "copied" {
		t.Fatalf("lost publication race: %+v, error=%+v", result, result.Error)
	}
	if got, err := os.ReadFile(result.SDLCDB); err != nil || string(got) != string(other) {
		t.Fatalf("overwrote competing canonical file: %q, %v", got, err)
	}
	if err := os.Remove(result.SDLCDB); err != nil {
		t.Fatal(err)
	}
	quest, err := sql.Open("sqlite", result.QuestDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = quest.Close() })
	if _, err := quest.Exec("UPDATE quests SET name='Independent edit' WHERE id='q1'"); err != nil {
		t.Fatal(err)
	}
	result = RunLegacyCutover(t.Context(), project, false)
	if result.Error == nil || result.Error.Kind != "quest_destination_conflict" {
		t.Fatalf("accepted a mixed replay with the same count: %+v, error=%+v", result, result.Error)
	}
	if _, err := os.Stat(result.SDLCDB); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published SDLC despite a quest conflict: %v", err)
	}
	if _, err := quest.Exec("UPDATE quests SET name='The quest' WHERE id='q1'"); err != nil {
		t.Fatal(err)
	}
	if err := quest.Close(); err != nil {
		t.Fatal(err)
	}
	result = RunLegacyCutover(t.Context(), project, false)
	if result.Status != "migrated" || result.QuestStatus != "already_copied" {
		t.Errorf("an exact replay could not complete: %+v, error=%+v", result, result.Error)
	}
}

func TestLegacyCutoverFenceAfterPreflight(t *testing.T) {
	result := seedLegacyCutover(t)
	stateDir := filepath.Dir(result.SourceDB)
	opened, err := OpenSQLite(result.SourceDB, filepath.Dir(stateDir), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", result.SourceDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO projects (id, name, created_at, updated_at) VALUES ('p1','project','2025-01-01T00:00:00.000000000Z','2025-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	identity, err := os.Stat(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	state, err := os.OpenRoot(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	cutover := legacyCutover{root: state, identity: identity, syncHandle: func(_ string, dir *os.File) error { return dir.Sync() }}
	if !cutover.plan(t.Context(), &result) {
		t.Fatalf("preflight: %+v, error=%+v", result, result.Error)
	}
	if _, err := db.Exec("UPDATE decision_migration_control SET phase='maintenance' WHERE singleton=1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cutover.apply(t.Context(), &result)
	if result.Error == nil || result.Error.Kind != "owner_fenced" || result.BackupDB != "" {
		t.Errorf("reserved check did not refuse the new fence: %+v, error=%+v", result, result.Error)
	}
	for _, path := range []string{result.SDLCDB, result.QuestDB} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("owner refusal created %s: %v", path, err)
		}
	}
}

func TestLegacyCutoverCompetingWriter(t *testing.T) {
	result := seedLegacyCutover(t)
	project := filepath.Dir(filepath.Dir(result.SourceDB))
	var second migrate.ProjectStoreResult
	ctx := coreplugin.WithProgress(t.Context(), func(string) {
		second = RunLegacyCutover(t.Context(), project, false)
	})
	result = RunLegacyCutover(ctx, project, false)
	if second.Error == nil || second.Error.Kind != "project_store_busy" || second.BackupDB != "" {
		t.Errorf("competing cutover was not fenced: %+v, error=%+v", second, second.Error)
	}
	if result.Status != "migrated" {
		t.Errorf("first cutover did not finish: %+v, error=%+v", result, result.Error)
	}
}

func TestLegacyCutoverRefusesIncompleteLayout(t *testing.T) {
	for _, item := range []struct {
		name   string
		change func(*testing.T, migrate.ProjectStoreResult)
		kind   string
	}{
		{"canonical companion", func(t *testing.T, result migrate.ProjectStoreResult) {
			if err := os.WriteFile(result.SDLCDB+"-wal", nil, 0600); err != nil {
				t.Fatal(err)
			}
		}, "destination_occupied"},
		{"linked source", func(t *testing.T, result migrate.ProjectStoreResult) {
			if err := os.Link(result.SourceDB, result.SourceDB+".alias"); err != nil {
				t.Fatal(err)
			}
		}, "invalid_store_layout"},
		{"legacy companion only", func(t *testing.T, result migrate.ProjectStoreResult) {
			if err := os.Remove(result.SourceDB); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(result.SourceDB+"-wal", nil, 0600); err != nil {
				t.Fatal(err)
			}
		}, "legacy_cleanup_required"},
		{"missing quest table", func(t *testing.T, result migrate.ProjectStoreResult) {
			db, err := sql.Open("sqlite", result.SourceDB)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.Exec("DROP TABLE strands"); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		}, "incomplete_quest_layout"},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture := seedLegacyCutover(t)
			item.change(t, fixture)
			result := RunLegacyCutover(t.Context(), filepath.Dir(filepath.Dir(fixture.SourceDB)), false)
			if result.Error == nil || result.Error.Kind != item.kind || result.BackupDB != "" {
				t.Errorf("unsafe layout was not refused before backup: %+v, error=%+v", result, result.Error)
			}
			for _, leaf := range []string{result.SDLCDB, result.QuestDB} {
				if _, err := os.Stat(leaf); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unsafe layout created %q: %v", leaf, err)
				}
			}
		})
	}
}

func TestLegacyCutoverReportsStagingCleanupFailure(t *testing.T) {
	result := seedLegacyCutover(t)
	var staging string
	runLegacyCutover(t.Context(), &result, func(stage string, dir *os.File) error {
		if stage == "publish" {
			matches, err := filepath.Glob(filepath.Join(dir.Name(), ".legacy-install-*"))
			if err != nil || len(matches) != 1 {
				t.Fatalf("expected one staging directory: %v, %v", matches, err)
			}
			staging = matches[0]
			if err := os.WriteFile(filepath.Join(staging, "retained"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			return &os.PathError{Op: "sync", Path: dir.Name(), Err: syscall.EIO}
		}
		return dir.Sync()
	})
	if result.Status != "incomplete" || result.Error == nil || result.Error.Kind != "publish_durability_uncertain" ||
		!strings.Contains(result.Error.Message, "removing cutover staging entry") ||
		result.StagingDir != staging || !strings.Contains(result.Error.Message, staging) || !strings.Contains(result.Error.Message, syscall.EIO.Error()) {
		t.Fatalf("expected both publication and staging errors: %+v, error=%+v", result, result.Error)
	}
	for _, path := range []string{result.SourceDB, result.SDLCDB, result.BackupDB, filepath.Join(staging, "retained")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing recovery file %q: %v", path, err)
		}
	}
}

func TestLegacyCutoverThroughProjectSymlink(t *testing.T) {
	fixture := seedLegacyCutover(t)
	project := filepath.Dir(filepath.Dir(fixture.SourceDB))
	alias := filepath.Join(t.TempDir(), "project-alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	result := RunLegacyCutover(t.Context(), alias, false)
	if result.Status != "migrated" || result.Error != nil {
		t.Fatalf("cutover through %q failed: %+v, error=%+v", alias, result, result.Error)
	}
	for _, path := range []string{fixture.SDLCDB, result.BackupDB, filepath.Join(result.ArchiveDir, "weft.db")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing cutover artifact %q: %v", path, err)
		}
	}
}

func TestLegacyCutoverStagingRejectsDifferentDirectory(t *testing.T) {
	projectStore := t.TempDir()
	other := t.TempDir()
	root, err := os.OpenRoot(projectStore)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	const leaf = "snapshot.backup"
	if err := os.WriteFile(filepath.Join(projectStore, leaf), []byte("same basename"), 0600); err != nil {
		t.Fatal(err)
	}
	cutover := legacyCutover{root: root}
	err = cutover.stageSnapshot(filepath.Join(other, leaf), "staged")
	if err == nil || !strings.Contains(err.Error(), "outside the observed store directory") {
		t.Fatalf("accepted a backup from a different directory: %v", err)
	}
	if _, err := root.Stat("staged"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("foreign backup created a staged copy: %v", err)
	}
}
