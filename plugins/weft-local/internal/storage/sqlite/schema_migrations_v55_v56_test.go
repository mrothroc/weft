package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Historical review DDL copied from schema.go at the characterization commit.
const reviewResultsV55DDL = `CREATE TABLE review_results (
    id            TEXT PRIMARY KEY,
    task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    release_id    TEXT,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    source_sha    TEXT NOT NULL DEFAULT '',
    reviewed_at   TEXT NOT NULL,
    created_at    TEXT NOT NULL
);

CREATE INDEX idx_review_results_task ON review_results(task_id);
CREATE INDEX idx_review_results_release
    ON review_results(release_id, review_type, created_at);

`

func oldReviewFixture(t *testing.T) (*SQLiteStore, string, []columnTuple, map[string]string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sdlc.db")
	store, err := New(path, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("DROP TABLE review_results"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(reviewResultsV55DDL); err != nil {
		t.Fatal(err)
	}
	cols := pragmaTableColumns(t, store.db, "review_results")
	seedSentinelRow(t, store.db, "review_results", reviewResultsSentinelSpec)
	if _, err := store.db.Exec("UPDATE review_results SET rowid=73"); err != nil {
		t.Fatal(err)
	}
	values := selectColumnValues(t, store.db, "review_results", cols)
	removeAttestationCutoverForHistoricalFixture(t, store.db)
	if _, err := store.db.Exec("UPDATE _weft_meta SET value='55' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	return store, path, cols, values
}
func TestReleaseReviewMigrationPreservesHistoricalColumnsAndRowid(t *testing.T) {
	store, path, cols, values := oldReviewFixture(t)
	// Seed a valid parent for the historical task FK, independently of review DDL.
	seedSentinelRow(t, store.db, "projects", tableSentinelSpec{overrides: map[string]string{"id": "p1", "status": "active", "priority": "high"}})
	seedSentinelRow(t, store.db, "tasks", tasksSentinelSpec)
	if _, err := store.db.Exec("UPDATE tasks SET id='t1'"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened: %v", err)
		}
	}()
	assertEveryColumnPreserved(t, "release review migration", reopened.db, "review_results", cols, values)
	var rowid int
	var evidence string
	if err := reopened.db.QueryRow("SELECT rowid,evidence_json FROM review_results").Scan(&rowid, &evidence); err != nil {
		t.Fatal(err)
	}
	if rowid != 73 || evidence != "" {
		t.Fatalf("legacy row mutated: rowid=%d evidence=%q", rowid, evidence)
	}
	rows, err := reopened.db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Fatal("foreign key violation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, idx := range []string{"idx_review_results_task", "idx_review_results_release"} {
		var count int
		if err := reopened.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&count); err != nil || count != 1 {
			t.Fatalf("index %s lost: %d/%v", idx, count, err)
		}
	}
	ctx := context.Background()
	releaseRow, err := reopened.CreateReviewResult(ctx, model.CreateReviewResult{ReleaseID: "release", ReviewType: "code", Verdict: "escalate", FindingsJSON: "[]", EvidenceJSON: `{"complete":false}`})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.GetReviewResult(ctx, releaseRow.ID)
	if err != nil || !reflect.DeepEqual(got, releaseRow) {
		t.Fatalf("taskless evidence roundtrip: %+v/%v", got, err)
	}
	if _, err := reopened.CreateReviewResult(ctx, model.CreateReviewResult{ReviewType: "code", Verdict: "approved"}); err == nil {
		t.Fatal("taskless unscoped row admitted")
	}
	if _, err := reopened.CreateReviewResult(ctx, model.CreateReviewResult{ReleaseID: "release", ReviewType: "design", Verdict: "approved"}); err == nil {
		t.Fatal("taskless non-code row admitted")
	}
	if _, err := reopened.db.Exec("DELETE FROM tasks WHERE id='t1'"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := reopened.db.QueryRow("SELECT count(*) FROM review_results").Scan(&count); err != nil || count != 1 {
		t.Fatalf("cascade must retain taskless release row: %d/%v", count, err)
	}
}
func TestReleaseReviewMigrationRollback(t *testing.T) {
	store, _, cols, values := oldReviewFixture(t)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	if _, err := store.db.Exec("DROP INDEX idx_review_results_task; CREATE INDEX idx_review_results_task ON tasks(id)"); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateSchema(55); err == nil {
		t.Fatal("injected index conflict did not fail migration")
	}
	backups, err := filepath.Glob(store.dbPath + ".pre-migration-v55-*.backup")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backup was lost after the migration failed: %v, %v", backups, err)
	}
	assertEveryColumnPreserved(t, "rollback", store.db, "review_results", cols, values)
	var version string
	if err := store.db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != "55" {
		t.Fatalf("failed upgrade committed: %s/%v", version, err)
	}
	var absent sql.NullString
	if err := store.db.QueryRow("SELECT name FROM sqlite_master WHERE name='_review_results_v56_rebuild'").Scan(&absent); err != sql.ErrNoRows {
		t.Fatalf("rebuild leaked: %v", err)
	}
}
