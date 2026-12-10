package escalation

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func guardReadError(rows *sql.Rows, err error) error {
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
	}
	return rows.Err()
}

func TestOldNameViewEvaluationMechanisms(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	for _, expression := range []string{
		`json('upgrade required: use current binary')`,
		`json_extract('{}','upgrade required: use current binary')`,
	} {
		if _, err = db.Exec(`DROP VIEW IF EXISTS probe;CREATE VIEW probe AS SELECT ` + expression + ` AS diagnostic`); err != nil {
			t.Fatal(err)
		}
		var count int
		if err = db.QueryRow(`SELECT count(*) FROM probe`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("column-only expression count=%d error=%v", count, err)
		}
		t.Logf("column-only %s: count(*)=%d", expression, count)
		if _, err = db.Exec(`DROP VIEW probe;CREATE VIEW probe AS SELECT 'upgrade required' AS diagnostic FROM (SELECT 1) WHERE ` + expression + ` IS NOT NULL`); err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{`SELECT count(*) FROM probe`, `SELECT * FROM probe`, `SELECT diagnostic FROM probe`} {
			err = guardReadError(db.Query(q))
			if err == nil {
				t.Fatal("predicate expression did not refuse", q)
			}
			t.Logf("predicate %s: %s: %v", expression, q, err)
			if strings.HasPrefix(expression, "json_extract") && !strings.Contains(err.Error(), "upgrade required: use current binary") {
				t.Fatal("error lost upgrade instruction", err)
			}
		}
	}
}

func TestOldNameReadsFailLoudlyAcrossUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	old.SetMaxOpenConns(1)
	ddl, err := os.ReadFile("testdata/schema_v0.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	queries := []string{
		`SELECT count(*) FROM escalations`, `SELECT * FROM escalations`, `SELECT id FROM escalations`,
		`SELECT count(*) FROM _escalation_meta`, `SELECT * FROM _escalation_meta`, `SELECT value FROM _escalation_meta`,
		`SELECT count(*) FROM escalations WHERE task_id='missing'`,
		`SELECT id FROM escalations WHERE resolved_at IS NULL`,
		`SELECT value FROM _escalation_meta WHERE key='schema_version'`,
	}
	var statements []*sql.Stmt
	for _, q := range queries {
		stmt, e := old.Prepare(q)
		if e != nil {
			t.Fatal(e)
		}
		statements = append(statements, stmt)
		defer func() { _ = stmt.Close() }()
	}
	current, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = current.Close() }()
	for i, q := range queries {
		t.Run(q, func(t *testing.T) {
			for label, readErr := range map[string]error{
				"held prepared reader": guardReadError(statements[i].Query()),
				"current connection":   guardReadError(current.db.Query(q)),
			} {
				if readErr == nil || !strings.Contains(readErr.Error(), "upgrade required: use current binary") {
					t.Errorf("%s: expected upgrade error, got %v", label, readErr)
				}
			}
		})
	}
	// Run precisely the historical table declarations, without the indexes whose
	// creation on a view is intentionally refused by the historical initializer.
	for _, statement := range strings.Split(string(ddl), ";") {
		if strings.HasPrefix(strings.TrimSpace(statement), "CREATE TABLE") {
			if _, err = old.Exec(statement); err != nil {
				t.Fatal("historical table declaration was not a no-op", err)
			}
		}
	}
	for _, table := range []string{"escalations", "_escalation_meta"} {
		var kind string
		if err = old.QueryRow(`SELECT type FROM sqlite_master WHERE name=?`, table).Scan(&kind); err != nil || kind != "view" {
			t.Fatal("guard name became writable", table, kind, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO escalations(id,task_id,question,created_at) VALUES('forbidden','task','question','date')`,
		`UPDATE escalations SET answer='forbidden'`, `DELETE FROM escalations`,
		`INSERT INTO _escalation_meta(key,value) VALUES('forbidden','value')`,
		`UPDATE _escalation_meta SET value='forbidden'`, `DELETE FROM _escalation_meta`,
	} {
		if _, err = old.Exec(q); err == nil {
			t.Error("old mutation succeeded", q)
		}
	}
	created, err := current.CreateEscalation(t.Context(), &Escalation{TaskID: "task", Question: "current question"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = current.ResolveEscalation(t.Context(), created.ID, "answer", "operator"); err != nil {
		t.Fatal(err)
	}
	if got, err := current.GetEscalation(t.Context(), created.ID); err != nil || got.Answer != "answer" {
		t.Fatal("current read changed", got, err)
	}
}

func TestOldNameGuardPreviousViewReplay(t *testing.T) {
	for _, stamp := range []string{"0", "1"} {
		t.Run(stamp, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.db")
			s, err := NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec(`DROP VIEW escalations;DROP VIEW _escalation_meta;
CREATE VIEW escalations AS SELECT 'store requires current binary' AS store_requires_current_binary;
CREATE VIEW _escalation_meta AS SELECT 'store requires current binary' AS store_requires_current_binary;
UPDATE _decision_inbox_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = NewStore(path)
			if err != nil {
				t.Fatal("previous guard shape was not repaired", err)
			}
			defer func() { _ = s.Close() }()
			for _, table := range []string{"escalations", "_escalation_meta"} {
				err = guardReadError(s.db.Query(`SELECT count(*) FROM ` + table))
				if err == nil || !strings.Contains(err.Error(), "upgrade required: use current binary") {
					t.Errorf("replay left a silent guard for %s: %v", table, err)
				}
			}
		})
	}
}
