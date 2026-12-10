package escalation

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestOldEscalationOpenerRefusedAfterOwnerUpgrade(t *testing.T) {
	for _, stamp := range []string{"0", "1"} {
		t.Run(stamp, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.db")
			legacyDDL, err := os.ReadFile("testdata/schema_v0.sql")
			if err != nil {
				t.Fatal(err)
			}
			old, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = old.Close() }()
			old.SetMaxOpenConns(1)
			if _, err = old.Exec(string(legacyDDL)); err != nil {
				t.Fatal(err)
			}
			original := &Escalation{ID: "retained", TaskID: "task", Question: "Choose?", Options: []string{"yes", "no"}, Metadata: map[string]string{"worktree_path": "inspection"}, CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), ExecutorName: "fixture", ContextSummary: "original context", WorktreePath: "dedicated-inspection"}
			if _, err = old.Exec(`INSERT INTO escalations(id,task_id,question,options_json,metadata_json,created_at,executor_name,context_summary,worktree_path) VALUES(?,?,?,?,?,?,?,?,?)`, original.ID, original.TaskID, original.Question, `["yes","no"]`, `{"worktree_path":"inspection"}`, "2026-11-01T00:00:00.000000000Z", original.ExecutorName, original.ContextSummary, original.WorktreePath); err != nil {
				t.Fatal(err)
			}
			if stamp == "1" {
				if _, err = old.Exec(ownerMigrationDDL + `INSERT INTO escalation_owner_control(singleton,phase,epoch,migration_id,source_fingerprint,mapping_digest,provider_namespace,repo_root,plan) VALUES(1,'legacy',0,'','','','','','{}');INSERT INTO _escalation_meta VALUES('schema_version','1');`); err != nil {
					t.Fatal(err)
				}
				for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
					if _, err = old.Exec(`CREATE TRIGGER escalation_maintenance_` + op + ` BEFORE ` + op + ` ON escalations WHEN NOT EXISTS(SELECT 1 FROM escalation_owner_control WHERE ` + sqliteguard.LegacyPredicate + `) BEGIN SELECT RAISE(ABORT,'decision_migration_blocked'); END`); err != nil {
						t.Fatal(err)
					}
				}
			}
			// Retain prepared statements across the schema change, as a running older
			// process can retain an already-open connection and prepared writer.
			queries := []string{
				`INSERT INTO escalations(id,task_id,question,created_at) VALUES('forbidden','task','old write','2026-11-01T00:00:00.000000000Z')`,
				`UPDATE escalations SET answer='forbidden' WHERE id='retained'`,
				`DELETE FROM escalations WHERE id='retained'`,
			}
			var prepared []*sql.Stmt
			for _, q := range queries {
				stmt, e := old.Prepare(q)
				if e != nil {
					t.Fatal(e)
				}
				prepared = append(prepared, stmt)
				defer func() { _ = stmt.Close() }()
			}
			administrative, e := OpenMigrationOwner(path)
			if administrative != nil {
				_ = administrative.Close()
			}
			if e == nil {
				t.Fatal("administrative opener accepted an unguarded namespace")
			}
			current, err := NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = current.Close() }()
			before, err := current.ListAllEscalations(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err = old.Exec(string(legacyDDL)); err == nil {
				t.Error("historical initializer accepted the migrated store")
			}
			for _, stmt := range prepared {
				if _, err = stmt.Exec(); err == nil {
					t.Error("historical prepared writer changed the migrated store")
				}
			}
			for _, q := range []string{`SELECT id FROM escalations`, `SELECT value FROM _escalation_meta`} {
				rows, e := old.Query(q)
				if rows != nil {
					_ = rows.Close()
				}
				if e == nil {
					t.Error("historical reader reported an authoritative result", q)
				}
			}
			after, err := current.ListAllEscalations(t.Context())
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("old writer changed retained history", before, after, err)
			}
			if len(after) != 1 || after[0].Question != original.Question {
				t.Fatal("upgrade lost the original row", after)
			}
			for _, name := range []string{"escalations", "_escalation_meta"} {
				var count int
				if err = current.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&count); err != nil || count != 0 {
					t.Error("old writable table survived", name, count, err)
				}
			}
			created, err := current.CreateEscalation(t.Context(), &Escalation{TaskID: "task", Question: "current write"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = current.ResolveEscalation(t.Context(), created.ID, "answer", "operator"); err != nil {
				t.Fatal("current resolution refused", err)
			}
		})
	}

}

func TestOwnerInboxGuardReplayAndRepair(t *testing.T) {
	for _, stamp := range []string{"0", "1"} {
		t.Run(stamp, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.db")
			s, err := NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec(`DROP VIEW escalations;DROP VIEW _escalation_meta;UPDATE _decision_inbox_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			var count int
			if err = s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='view' AND name IN ('escalations','_escalation_meta')`).Scan(&count); err != nil || count != 2 {
				t.Fatal("old-name guards not repaired", count, err)
			}
			if _, err = s.db.Exec(`DROP VIEW escalations;CREATE VIEW escalations AS SELECT 1`); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			opened, err := NewStore(path)
			if opened != nil {
				_ = opened.Close()
			}
			var incompatible *sqliteguard.SchemaError
			if !errors.As(err, &incompatible) {
				t.Fatal("incompatible guard silently replaced", err)
			}
		})
	}
}

func TestOwnerInboxGuardAllowsIndependentSchemaChanges(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "shared.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err = s.db.Exec(`CREATE TABLE independent_fixture(value TEXT);INSERT INTO independent_fixture VALUES('retained');ALTER TABLE independent_fixture RENAME TO renamed_fixture`); err != nil {
		t.Fatal("guard interfered with independent schema", err)
	}
	var value string
	if err = s.db.QueryRow(`SELECT value FROM renamed_fixture`).Scan(&value); err != nil || value != "retained" {
		t.Fatal(value, err)
	}
}
