package sqlite

import (
	"path/filepath"
	"testing"
)

func TestEnvironmentProblemsMigrationV84V85(t *testing.T) {
	for _, mode := range []string{"fresh", "upgrade", "restamp", "partial"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "sdlc.db")
			if mode != "fresh" {
				db := releasedReleaseReviewRequestFixture(t, path)
				tx, err := db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				if err = migrateReleaseReviewRequest(tx); err != nil {
					t.Fatal(err)
				}
				if _, err = tx.Exec("UPDATE _weft_meta SET value='84' WHERE key='schema_version'"); err != nil {
					t.Fatal(err)
				}
				if mode == "restamp" || mode == "partial" {
					if _, err = tx.Exec(environmentProblemDDL); err != nil {
						t.Fatal(err)
					}
					if mode == "partial" {
						if _, err = tx.Exec("DROP TRIGGER environment_problems_delete"); err != nil {
							t.Fatal(err)
						}
					}
				}
				if err = tx.Commit(); err != nil {
					t.Fatal(err)
				}
				if err = db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			s, err := New(path, root, false)
			if mode == "partial" {
				if err == nil {
					_ = s.Close()
					t.Fatal("accepted incomplete report schema")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err = verifyEnvironmentProblems(s.db); err != nil {
				t.Fatal(err)
			}
			var n int
			if err = s.db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND tbl_name='run_environment_problems' AND name GLOB 'decision_maintenance_*'").Scan(&n); err != nil || n != 3 {
				t.Fatalf("maintenance triggers=%d: %v", n, err)
			}
		})
	}
}
