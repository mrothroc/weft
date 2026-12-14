package sqlite

import (
	"path/filepath"
	"testing"
)

func TestContinuationMigration(t *testing.T) {
	for _, mode := range []string{"upgrade", "restamp", "incompatible"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "old.db")
			db := releasedProcessSchema71(t, path)
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			for _, step := range migrationSteps {
				if step.from >= 71 && step.to < continuationSchemaVersion {
					if err = step.exec(tx); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err = tx.Exec("UPDATE _weft_meta SET value=? WHERE key='schema_version'", continuationSchemaVersion-1); err != nil {
				t.Fatal(err)
			}
			if mode != "upgrade" {
				ddl := continuationDDL
				if mode == "incompatible" {
					ddl = "CREATE TABLE run_continuations(request_id TEXT)"
				}
				if _, err = tx.Exec(ddl); err != nil {
					t.Fatal(err)
				}
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := New(path, root, false)
			if mode == "incompatible" {
				if err == nil {
					_ = s.Close()
					t.Fatal("accepted incompatible grant table")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			var ddl string
			if err = s.db.QueryRow("SELECT sql FROM sqlite_schema WHERE name='run_continuations'").Scan(&ddl); err != nil || normalizedDispatchDDL(ddl) != normalizedDispatchDDL(continuationDDL) {
				t.Fatal(ddl, err)
			}
		})
	}
}
