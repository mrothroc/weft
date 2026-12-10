package sqlite

import (
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestReleaseCodeReviewDeferralMigration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "upgrade.db")
	old, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	project, err := old.CreateProject(ctx, model.CreateProject{Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := old.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := old.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "backlog", AcceptanceCriteria: "TestDeferredBehavior"})
	if err != nil {
		t.Fatal(err)
	}
	review, err := old.CreateReviewResult(ctx, model.CreateReviewResult{ReleaseID: release.ID, ReviewType: "code", Verdict: "needs_revision", FindingsJSON: "[]", EvidenceJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	// The predecessor has precisely the same entity tables and no deferral table.
	if _, err := old.db.Exec(`DROP TABLE IF EXISTS release_code_review_deferrals;
		UPDATE _weft_meta SET value='75' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	var absent int
	if err := old.db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name='release_code_review_deferrals'`).Scan(&absent); err != nil || absent != 0 {
		t.Fatalf("predecessor unexpectedly has the audit table: %d, %v", absent, err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	fresh, err := New(filepath.Join(root, "fresh.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }()
	readDDL := func(t *testing.T, s *SQLiteStore) string {
		t.Helper()
		var ddl string
		if err := s.db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='release_code_review_deferrals'`).Scan(&ddl); err != nil {
			t.Fatalf("read audit table DDL: %v", err)
		}
		return ddl
	}
	for _, phase := range []string{"upgrade", "reopen"} {
		t.Run(phase, func(t *testing.T) {
			upgraded, err := New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = upgraded.Close() }()
			if got, want := readDDL(t, upgraded), readDDL(t, fresh); got != want {
				t.Fatalf("audit table DDL differs from fresh: %s, want %s", got, want)
			}
			for _, check := range []struct{ query, id, want string }{
				{"SELECT acceptance_criteria FROM tasks WHERE id=?", task.ID, task.AcceptanceCriteria},
				{"SELECT status FROM releases WHERE id=?", release.ID, release.Status},
				{"SELECT evidence_json FROM review_results WHERE id=?", review.ID, review.EvidenceJSON},
			} {
				var got string
				if err := upgraded.db.QueryRow(check.query, check.id).Scan(&got); err != nil || got != check.want {
					t.Fatalf("prior row changed: %q, %v, want %q", got, err, check.want)
				}
			}
			rows, err := upgraded.db.Query(`SELECT name FROM pragma_table_info('release_code_review_deferrals') WHERE pk>0 ORDER BY pk`)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			var key []string
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					t.Fatal(err)
				}
				key = append(key, name)
			}
			if err := rows.Err(); err != nil || !reflect.DeepEqual(key, []string{"release_id", "review_result_id", "finding_id"}) {
				t.Fatalf("audit primary key: %v, %v", key, err)
			}
		})
	}
}
