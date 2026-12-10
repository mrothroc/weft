package storeinit

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Historical v56 DDL copied from schema.go on the pre-migration main branch.
const historicalReviewResultsV56 = `CREATE TABLE review_results (
    id            TEXT PRIMARY KEY,
    task_id       TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    release_id    TEXT,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    source_sha    TEXT NOT NULL DEFAULT '',
    reviewed_at   TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    evidence_json TEXT NOT NULL DEFAULT '',
    CHECK(task_id IS NOT NULL OR (review_type = 'code' AND release_id IS NOT NULL AND length(release_id) > 0))
);

CREATE INDEX idx_review_results_task ON review_results(task_id);
CREATE INDEX idx_review_results_release
    ON review_results(release_id, review_type, created_at);

`

// Query all PRAGMA fields and every discovered data column independently of the
// migration's INSERT list, so an omitted column cannot evade the preservation check.
func reviewMigrationRows(t *testing.T, db *sql.DB, query string) [][]any {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	names, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var result [][]any
	for rows.Next() {
		values := make([]any, len(names))
		targets := make([]any, len(names))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func reviewMigrationExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func historicalStructuralReviewFixture(t *testing.T) (string, string, storage.Store, []string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	s, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeStore(t, s) })
	db := s.(interface{ DB() *sql.DB }).DB()
	project, err := s.CreateProject(context.Background(), model.CreateProject{Name: "migration fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(context.Background(), model.CreateTask{ProjectID: project.ID, Title: "migration fixture"})
	if err != nil {
		t.Fatal(err)
	}
	reviewMigrationExec(t, db, "DROP TABLE adhoc_task_guards")
	reviewMigrationExec(t, db, "DROP TABLE adhoc_task_receipts")
	reviewMigrationExec(t, db, "DELETE FROM _weft_meta WHERE key='adhoc_store_id'")
	reviewMigrationExec(t, db, "DROP TABLE design_review_attestations")
	reviewMigrationExec(t, db, "DROP TABLE design_approval_grandfathers")
	reviewMigrationExec(t, db, "DELETE FROM _weft_meta WHERE key='design_attestation_cutover_v58'")
	reviewMigrationExec(t, db, "DROP TABLE review_results")
	reviewMigrationExec(t, db, historicalReviewResultsV56)
	reviewMigrationExec(t, db, "CREATE INDEX idx_review_results_evidence_fixture ON review_results(evidence_json) WHERE evidence_json <> ''")
	var columns []string
	for _, column := range reviewMigrationRows(t, db, "PRAGMA table_info(review_results)") {
		columns = append(columns, column[1].(string))
	}
	quoted := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for i, name := range columns {
		quoted[i] = `"` + name + `"`
		placeholders[i] = "?"
	}
	for i, rowid := range []int{73, 211} {
		values := make([]any, len(columns))
		overrides := map[string]any{"id": []string{"z-earlier", "a-latest"}[i], "task_id": task.ID, "release_id": "release-fixture", "review_type": "code", "verdict": "approved", "findings_json": "[]", "reviewed_at": "2026-01-01T00:00:00.000000000Z", "created_at": []string{"2026-02-01T00:00:00.000000000Z", "2026-01-01T00:00:00.000000000Z"}[i], "evidence_json": fmt.Sprintf(`{"sentinel":%d}`, i)}
		for j, name := range columns {
			values[j] = fmt.Sprintf("%s-sentinel-%d", name, i)
			if v, ok := overrides[name]; ok {
				values[j] = v
			}
		}
		reviewMigrationExec(t, db, "INSERT INTO review_results ("+strings.Join(quoted, ",")+") VALUES ("+strings.Join(placeholders, ",")+")", values...)
		reviewMigrationExec(t, db, "UPDATE review_results SET rowid=? WHERE id=?", rowid, overrides["id"])
	}
	reviewMigrationExec(t, db, "UPDATE _weft_meta SET value='56' WHERE key='schema_version'")
	return root, path, s, quoted
}

func TestOpenSQLite_StructuralReviewMigrationPreservesHistoricalRecords(t *testing.T) {
	root, path, s, columns := historicalStructuralReviewFixture(t)
	db := s.(interface{ DB() *sql.DB }).DB()
	query := "SELECT rowid," + strings.Join(columns, ",") + " FROM review_results ORDER BY rowid"
	data := reviewMigrationRows(t, db, query)
	shape := reviewMigrationRows(t, db, "PRAGMA table_info(review_results)")
	indexes := reviewMigrationRows(t, db, "SELECT name,sql FROM sqlite_master WHERE type='index' AND tbl_name='review_results' ORDER BY name")
	foreignKeys := reviewMigrationRows(t, db, "PRAGMA foreign_key_list(review_results)")
	latest, err := s.GetLatestReviewResult(context.Background(), "release-fixture", "code")
	if err != nil || latest == nil || latest.ID != "a-latest" {
		t.Fatalf("historical rowid selection: %+v / %v", latest, err)
	}
	closeStore(t, s)
	for open := 0; open < 2; open++ {
		upgraded, err := OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		db = upgraded.(interface{ DB() *sql.DB }).DB()
		for _, check := range []struct {
			name, query string
			want        [][]any
		}{
			{"every column and rowid", query, data},
			{"column shape", "PRAGMA table_info(review_results)", shape},
			{"every index", "SELECT name,sql FROM sqlite_master WHERE type='index' AND tbl_name='review_results' ORDER BY name", indexes},
			{"foreign keys", "PRAGMA foreign_key_list(review_results)", foreignKeys},
		} {
			if got := reviewMigrationRows(t, db, check.query); !reflect.DeepEqual(got, check.want) {
				t.Fatalf("open %d lost %s: got %#v want %#v", open, check.name, got, check.want)
			}
		}
		if violations := reviewMigrationRows(t, db, "PRAGMA foreign_key_check"); len(violations) != 0 {
			t.Fatalf("FK violations: %v", violations)
		}
		got, err := upgraded.GetLatestReviewResult(context.Background(), "release-fixture", "code")
		if err != nil || !reflect.DeepEqual(got, latest) {
			t.Fatalf("rowid-based latest selection changed: %+v / %v", got, err)
		}
		assertLedger(t, db)
		closeStore(t, upgraded)
	}
	upgraded, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, upgraded)
	for _, verdict := range []string{model.ReviewVerdictStructuralPreconditionPassed, model.ReviewVerdictUnableToEvaluate} {
		row, err := upgraded.CreateReviewResult(context.Background(), model.CreateReviewResult{TaskID: latest.TaskID, ReviewType: "design", Verdict: verdict, FindingsJSON: "[]", EvidenceJSON: `{"kind":"design_structural_review","version":1}`})
		if err != nil {
			t.Fatal(err)
		}
		got, err := upgraded.GetReviewResult(context.Background(), row.ID)
		if err != nil || !reflect.DeepEqual(got, row) {
			t.Fatalf("new verdict roundtrip: %+v / %v", got, err)
		}
	}
	db = upgraded.(interface{ DB() *sql.DB }).DB()
	if _, err := db.Exec("INSERT INTO review_results(id,review_type,verdict,reviewed_at,created_at) VALUES('unscoped','design','structural_precondition_passed','','')"); err == nil {
		t.Fatal("scope CHECK lost")
	}
	if _, err := db.Exec("INSERT INTO review_results(id,task_id,review_type,verdict,reviewed_at,created_at) VALUES('invalid-fk','missing','design','structural_precondition_passed','','')"); err == nil {
		t.Fatal("task FK lost")
	}
	reviewMigrationExec(t, db, "DELETE FROM tasks WHERE id=?", latest.TaskID)
	if rows := reviewMigrationRows(t, db, "SELECT id FROM review_results"); len(rows) != 0 {
		t.Fatalf("task cascade lost: %v", rows)
	}
}

func TestOpenSQLite_StructuralReviewMigrationRollback(t *testing.T) {
	root, path, s, columns := historicalStructuralReviewFixture(t)
	db := s.(interface{ DB() *sql.DB }).DB()
	// Force failure after the copy/drop/rename, proving the whole rebuild rolls back.
	reviewMigrationExec(t, db, "DROP INDEX idx_review_results_task")
	reviewMigrationExec(t, db, "CREATE INDEX idx_review_results_task ON tasks(id)")
	query := "SELECT rowid," + strings.Join(columns, ",") + " FROM review_results ORDER BY rowid"
	before := reviewMigrationRows(t, db, query)
	indexes := reviewMigrationRows(t, db, "SELECT name,sql FROM sqlite_master WHERE type='index' ORDER BY name")
	closeStore(t, s)
	failed, err := OpenSQLite(path, root, false)
	if failed != nil || err == nil || !strings.Contains(err.Error(), "idx_review_results_task") {
		t.Fatalf("injected rebuild failure: %v / %v", failed, err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	if got := reviewMigrationRows(t, raw, query); !reflect.DeepEqual(got, before) {
		t.Fatalf("failed rebuild changed rows: %v", got)
	}
	if got := reviewMigrationRows(t, raw, "SELECT name,sql FROM sqlite_master WHERE type='index' ORDER BY name"); !reflect.DeepEqual(got, indexes) {
		t.Fatalf("failed rebuild changed indexes: %v", got)
	}
	var version string
	if err := raw.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != "56" {
		t.Fatalf("failed rebuild stamped version: %s / %v", version, err)
	}
	if rows := reviewMigrationRows(t, raw, "SELECT name FROM sqlite_master WHERE name='_review_results_v57_rebuild'"); len(rows) != 0 {
		t.Fatal("temporary table leaked")
	}
	if _, err := raw.Exec("UPDATE review_results SET verdict='structural_precondition_passed'"); err == nil {
		t.Fatal("failed rebuild widened CHECK")
	}
	reviewMigrationExec(t, raw, "DROP INDEX idx_review_results_task")
	reviewMigrationExec(t, raw, "CREATE INDEX idx_review_results_task ON review_results(task_id)")
	closeErr := raw.Close()
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	repaired, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, repaired)
	assertLedger(t, repaired.(interface{ DB() *sql.DB }).DB())
}
