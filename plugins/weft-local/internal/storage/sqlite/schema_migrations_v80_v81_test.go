package sqlite

import (
	"path/filepath"
	"testing"
)

func TestHumanDecisionMigration(t *testing.T) {
	for _, mode := range []string{"upgrade", "restamp", "incompatible"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "released.db")
			db := releasedProcessSchema71(t, path)
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			for _, step := range migrationSteps {
				if step.from >= 71 && step.to < humanDecisionSchemaVersion {
					if err := step.exec(tx); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := tx.Exec("UPDATE _weft_meta SET value=? WHERE key='schema_version'", humanDecisionSchemaVersion-1); err != nil {
				t.Fatal(err)
			}
			if mode != "upgrade" {
				ddl := humanDecisionDDL
				if mode == "incompatible" {
					ddl = "CREATE TABLE human_decision_requests (request_id TEXT)"
				}
				if _, err := tx.Exec(ddl); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			upgraded, err := New(path, root, false)
			if mode == "incompatible" {
				if err == nil {
					_ = upgraded.Close()
					t.Fatal("foreign table accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = upgraded.Close() }()
			if v, err := upgraded.readStoredSchemaVersion(); err != nil || v != SchemaVersion || v != RegisteredSchemaVersion() {
				t.Fatalf("version %d: %v", v, err)
			}
			for _, s := range []*SQLiteStore{upgraded, newTestStore(t)} {
				if err := verifyHumanDecisionSchema(s.db); err != nil {
					t.Fatal(err)
				}
				for _, fence := range decisionMigrationFences("human_decision_requests") {
					var trigger string
					if err := s.db.QueryRow("SELECT sql FROM sqlite_schema WHERE type='trigger' AND name=?", fence.name).Scan(&trigger); err != nil || normalizedDispatchDDL(trigger) != normalizedDispatchDDL(fence.definition) {
						t.Fatalf("maintenance fence %q: %v", fence.name, err)
					}
				}
			}
		})
	}
}
