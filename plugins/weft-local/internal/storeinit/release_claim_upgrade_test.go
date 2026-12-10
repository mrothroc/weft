package storeinit_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fmt"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func TestOpenSQLite_ReleaseCheckedCompletionUpgrade(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "upgrade.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	historical, err := os.ReadFile("../storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(historical)); err != nil {
		t.Fatal(err)
	}
	const stamp = "2026-01-01T00:00:00.123456789Z"
	for _, query := range []string{
		"INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','Planning','" + stamp + "','" + stamp + "')",
		"INSERT INTO releases(id,project_id,name,status,created_at,updated_at) VALUES('release','project','Train','planned','" + stamp + "','" + stamp + "')",
		"INSERT INTO tasks(id,project_id,title,release_id,status,claimed_by,claimed_at,completed_at,created_at,updated_at) VALUES " +
			"('claimed','project','Claimed','release','claimed','owner','" + stamp + "',NULL,'" + stamp + "','" + stamp + "')," +
			"('reclaim','project','Reclaim',NULL,'claimed','owner','" + stamp + "',NULL,'" + stamp + "','" + stamp + "')," +
			"('planned','project','Planned','release','todo','',NULL,NULL,'" + stamp + "','" + stamp + "')," +
			"('design-backlog','project','Design backlog','release','needs_design','',NULL,NULL,'" + stamp + "','" + stamp + "')," +
			"('cancelled','project','Cancelled','release','cancelled','',NULL,NULL,'" + stamp + "','" + stamp + "')," +
			"('legacy-force','project','Legacy work','release','reviewing','',NULL,NULL,'" + stamp + "','" + stamp + "')," +
			"('legacy-batch','project','Legacy work batch','release','reviewing','',NULL,NULL,'" + stamp + "','" + stamp + "')," +
			"('completed','project','Completed','release','completed','',NULL,'" + stamp + "','" + stamp + "','" + stamp + "')",
		"INSERT INTO task_status_log(id,task_id,from_status,to_status,changed_by,changed_at) VALUES " +
			"('legacy-claim','legacy-force','todo','claimed','owner','" + stamp + "')," +
			"('legacy-design-claim','legacy-batch','design_resume','design_claimed','owner','" + stamp + "')",
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	svc := runtimeinit.NewRootTaskService(store, root, false)
	t.Run("in_flight_can_complete", func(t *testing.T) {
		got, err := svc.Complete(ctx, "claimed", "owner", "done")
		if err != nil || got.Status != model.TaskStatusCompleted {
			t.Fatalf("grandfathered completion: %+v, %v", got, err)
		}
	})
	t.Run("same_agent_reclaim_ends_exemption", func(t *testing.T) {
		if _, err := svc.Release(ctx, "reclaim", "owner", "release"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Claim(ctx, "reclaim", "owner"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Complete(ctx, "reclaim", "owner", "done"); !errors.Is(err, model.ErrInvalid) ||
			!strings.Contains(err.Error(), "must move to in_progress") {
			t.Fatalf("completion after re-claim without work = %v", err)
		}
	})
	t.Run("legacy_history_preserves_forced_completion", func(t *testing.T) {
		raw := store.(*sqlite.SQLiteStore).DB()
		for _, id := range []string{"claimed", "legacy-force", "legacy-batch"} {
			var evidence bool
			err := raw.QueryRow(`SELECT json_extract(action_audit, '$.legacy_claim_evidence')
				FROM task_status_log WHERE task_id=? AND json_extract(action_audit, '$.event')='grandfather'`, id).Scan(&evidence)
			if err != nil || !evidence {
				t.Fatalf("%s claim evidence = %v, err = %v", id, evidence, err)
			}
		}
		status := model.TaskStatusCompleted
		if _, err := svc.UpdateAndTransition(ctx, "legacy-force", service.TaskUpdateCommand{Status: &status, Force: true}); err != nil {
			t.Fatal(err)
		}
		count, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{ProjectID: "project", Status: model.TaskStatusReviewing},
			model.BatchTaskUpdate{Status: &status}, true)
		if err != nil || count != 1 {
			t.Fatalf("forced grandfathered batch completion: count=%d err=%v", count, err)
		}
	})
	t.Run("planned_claim_refused", func(t *testing.T) {
		if _, err := svc.Claim(ctx, "planned", "owner"); !errors.Is(err, model.ErrInvalid) ||
			!strings.Contains(err.Error(), "release release is still in \"planned\"") {
			t.Fatalf("planned claim = %v", err)
		}
	})
	t.Run("ineligible_rows_excluded", func(t *testing.T) {
		db := store.(*sqlite.SQLiteStore).DB()
		var count int
		if err := db.QueryRow("SELECT count(*) FROM task_status_log WHERE lifecycle_seq IS NOT NULL AND task_id IN ('completed','cancelled','planned','design-backlog')").Scan(&count); err != nil || count != 0 {
			t.Fatalf("ineligible events = %d, err = %v", count, err)
		}
	})
}

func TestProbeReleaseUpgradeIdenticalCustomStatus(t *testing.T) {
	historical, err := os.ReadFile("../storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		initial string
		want    int
	}{{"queued", 1}, {"waiting", 1}} {
		t.Run("initial_"+scenario.initial, func(t *testing.T) {
			root := t.TempDir()
			data := []byte(fmt.Sprintf(`process: {name: fixture}
initial: %s
states:
 - {name: queued}
 - {name: waiting}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: queued, to: [waiting, completed]}
 - {from: waiting, to: [queued, completed]}
`, scenario.initial))
			def, err := process.ParseAndValidate(data, "fixture")
			if err != nil || def.Initial != scenario.initial {
				t.Fatalf("workflow invalid: %v, %v", def, err)
			}
			if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), data, 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "upgrade.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err = db.Exec(string(historical)); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('p','Project','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at) VALUES('t','p','Task','queued','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');`); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			store, err := storeinit.OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			var got int
			var evidence bool
			if err := store.(*sqlite.SQLiteStore).DB().QueryRow(`SELECT count(*), coalesce(max(json_extract(action_audit,'$.legacy_claim_evidence')), -1) FROM task_status_log WHERE task_id='t' AND json_extract(action_audit,'$.event')='grandfather'`).Scan(&got, &evidence); err != nil || got != scenario.want || evidence {
				t.Fatalf("cutover deliberately over-includes queued task, workflow initial %q: grandfather events=%d, want=%d, claim evidence=%v, err=%v", scenario.initial, got, scenario.want, evidence, err)
			}
			status := model.TaskStatusCompleted
			svc := runtimeinit.NewRootTaskService(store, root, false)
			_, err = svc.UpdateAndTransition(t.Context(), "t", service.TaskUpdateCommand{Status: &status, Force: true})
			var refusal *taskpolicy.ReleaseCheckRequiredError
			const want = "task t must move to in_progress (or the workflow's work state) after claiming before completing"
			if !errors.As(err, &refusal) || refusal.Error() != want {
				t.Fatalf("over-included task with no claim evidence: %v", err)
			}

		})
	}
}

func TestOpenSQLite_ReleaseHistoryMigrationRollsBack(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollback.db")
	opened, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	raw := opened.(*sqlite.SQLiteStore).DB()
	steps := []string{
		"DROP INDEX IF EXISTS idx_task_status_log_lifecycle",
		"ALTER TABLE task_status_log DROP COLUMN lifecycle_seq",
		"ALTER TABLE task_status_log DROP COLUMN action_audit",
		"UPDATE _weft_meta SET value='73' WHERE key='schema_version'",
		"INSERT INTO projects(id,name,created_at,updated_at) VALUES ('p','Project','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z')",
		"INSERT INTO tasks(id,project_id,title,status,created_at,updated_at) VALUES ('a','p','A','reviewing','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z'), ('b','p','B','reviewing','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z')",
		`CREATE TRIGGER fail_second_grandfather BEFORE INSERT ON task_status_log
		 WHEN EXISTS (SELECT 1 FROM task_status_log)
		 BEGIN SELECT RAISE(FAIL,'injected grandfather insert failure'); END`,
	}
	for _, step := range steps {
		if _, err := raw.Exec(step); err != nil {
			t.Fatal(err)
		}
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}

	if store, err := storeinit.OpenSQLite(path, root, false); err == nil {
		_ = store.Close()
		t.Fatal("migration acknowledged a failed grandfather insert")
	} else if !strings.Contains(err.Error(), "injected grandfather insert failure") {
		t.Fatalf("open failed for wrong reason: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version, rows, columns, index int
	err = db.QueryRow(`SELECT
		(SELECT value FROM _weft_meta WHERE key='schema_version'),
		(SELECT count(*) FROM task_status_log),
		(SELECT count(*) FROM pragma_table_info('task_status_log') WHERE name IN ('lifecycle_seq','action_audit')),
		(SELECT count(*) FROM sqlite_master WHERE name='idx_task_status_log_lifecycle')`).Scan(&version, &rows, &columns, &index)
	if err != nil || version != 73 || rows != 0 || columns != 0 || index != 0 {
		t.Fatalf("partial migration: version=%d rows=%d columns=%d index=%d err=%v", version, rows, columns, index, err)
	}
	if _, err := db.Exec("DROP TRIGGER fail_second_grandfather"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	retry, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatalf("retry after removing the injected failure: %v", err)
	}
	defer func() { _ = retry.Close() }()
	err = retry.(*sqlite.SQLiteStore).DB().QueryRow(`SELECT count(*) FROM task_status_log
		WHERE json_extract(action_audit,'$.event')='grandfather'`).Scan(&rows)
	if err != nil || rows != 2 {
		t.Fatalf("retry grandfather rows=%d err=%v", rows, err)
	}
}
