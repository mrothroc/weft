package storeinit

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDecisionMigrationUpgradePreservesSchema70Data(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source.db")
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at) VALUES('undelivered','retained-task','root',1,'{"question":"choose","options":["yes"],"metadata":{"actor":"operator"},"worktree_path":"inspection"}','2026-11-01T00:00:00.100000000Z',NULL)`,
		`INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at) VALUES('delivered','retained-task','root',1,'{"answer":"yes","resolved_by":"operator","worktree_path":"inspection"}','2026-11-01T00:00:00.200000000Z','2026-11-01T01:00:00.200000000Z')`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	namespace, err := sqlite.NewSQLiteTaskLeaser(db, "fixture", nil).DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"retained-question", "pending-question"} {
		at := time.Date(2026, 11, 1, 0, 0, 0, 100000000+i, time.UTC)
		d := daemonproto.OutsideDecisionView{ID: id, EntityRef: "retained-task", Revision: "revision", Origin: "legacy", Question: "Choose a path?", Options: []string{"yes", "no"}, Metadata: map[string]string{"source": "original", "worktree_path": "metadata-inspection"}, CreatedAt: at, ExecutorName: "fixture", ContextSummary: "retained context", WorktreePath: "inspection", ConsumptionState: "unclaimed"}
		if i == 0 {
			resolved := at.Add(time.Hour)
			d.ResolvedAt = &resolved
			d.Answer = "yes"
			d.ResolvedBy = "operator"
		}
		record := storage.DecisionRecord{ProviderNamespace: namespace, RepoRoot: root, Decision: d}
		raw, e := json.Marshal(record)
		if e != nil {
			t.Fatal(e)
		}
		var resolved any
		if d.ResolvedAt != nil {
			resolved = timefmt.Format(*d.ResolvedAt)
		}
		if _, e = db.Exec(`INSERT INTO task_decisions(id,provider_namespace,repo_root,task_id,revision,outcome_id,created_at,resolved_at,worktree_path,consumption_state,tie_order,record) VALUES(?,?,?,?,?,'',?,?,?,'unclaimed',?,?)`, id, namespace, root, d.EntityRef, d.Revision, timefmt.Format(d.CreatedAt), resolved, d.WorktreePath, i+1, raw); e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec(`INSERT INTO task_decision_revisions(decision_id,revision) VALUES(?,?)`, id, d.Revision); e != nil {
			t.Fatal(e)
		}
	}
	queries := []string{`SELECT id,provider_namespace,repo_root,task_id,revision,outcome_id,created_at,resolved_at,worktree_path,consumption_state,tie_order,record FROM task_decisions ORDER BY id`, `SELECT pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at FROM pending_escalations ORDER BY pause_id`, `SELECT decision_id,revision FROM task_decision_revisions ORDER BY decision_id,revision`}
	before := make([][][]any, len(queries))
	for i, q := range queries {
		before[i] = reviewMigrationRows(t, db, q)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = schema70Opener(path); err != nil {
		t.Fatal("previous opener refused original fixture", err)
	}
	fresh, err := OpenSQLite(filepath.Join(root, "fresh.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }()
	for range 2 {
		opened, err := OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		db = opened.(*sqlite.SQLiteStore).DB()
		var version int
		if err = db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != sqlite.SchemaVersion {
			t.Fatal("additive migration did not reach expected version", version, err)
		}
		for _, table := range []string{"decision_migration_control", "decision_migration_records", "decision_migration_receipts"} {
			actual := reviewMigrationRows(t, db, `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('`+table+`') ORDER BY cid`)
			expected := reviewMigrationRows(t, fresh.(*sqlite.SQLiteStore).DB(), `SELECT cid,name,type,"notnull",dflt_value,pk FROM pragma_table_info('`+table+`') ORDER BY cid`)
			if !reflect.DeepEqual(actual, expected) {
				t.Fatal("fresh/upgraded owner columns disagree", table, actual, expected)
			}
		}
		for i, q := range queries {
			if after := reviewMigrationRows(t, db, q); !reflect.DeepEqual(before[i], after) {
				t.Fatal("upgrade changed retained data", q, before[i], after)
			}
		}
		if err = opened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// This is the previous opener's newer-schema refusal, with its frozen expected
// version. It intentionally does not call the new migration path.
func schema70Opener(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	var raw string
	if err = db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&raw); err != nil {
		return err
	}
	have, err := strconv.Atoi(raw)
	if err != nil {
		return err
	}
	return sqlite.RefuseNewerSchema(have, 70)
}
func TestDecisionMigrationOlderProviderOpenerRefused(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "new.db")
	opened, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = opened.Close(); err != nil {
		t.Fatal(err)
	}
	var mismatch *sqlite.SchemaVersionMismatchError
	err = schema70Opener(path)
	if !errors.As(err, &mismatch) || mismatch.Have != sqlite.SchemaVersion || mismatch.Want != 70 {
		t.Fatal("older opener accepted new schema", err)
	}
}
