package sqlite

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestMigrateV34ToV35_FreshDBAcceptsEscalate proves a fresh database
// initialized at the current schema carries the widened verdict CHECK and accepts
// verdict='escalate' on insert. This is the floor of an earlier fix: with
// the migration in place, escalated verdicts can be persisted by the
// plugin-internal sqlite store.
func TestMigrateV34ToV35_FreshDBAcceptsEscalate(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Seed a project + task so the review_results FK to tasks resolves.
	projectID, taskID := seedReviewResultPrereqs(t, s)

	// Write a review with verdict='escalate'. Pre-v35 this would fail
	// with a CHECK constraint violation; post-v35 it must succeed.
	ctx := context.Background()
	created, err := s.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       taskID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictEscalate,
		FindingsJSON: `[]`,
	})
	if err != nil {
		t.Fatalf("CreateReviewResult(verdict=escalate) on fresh v35+ DB: %v", err)
	}
	if created.Verdict != model.ReviewVerdictEscalate {
		t.Fatalf("created.Verdict = %q, want %q", created.Verdict, model.ReviewVerdictEscalate)
	}

	// Read back the row and confirm verdict round-trips.
	got, err := s.GetReviewResult(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetReviewResult: %v", err)
	}
	if got.Verdict != model.ReviewVerdictEscalate {
		t.Errorf("read-back verdict = %q, want %q", got.Verdict, model.ReviewVerdictEscalate)
	}

	// Sanity: the existing verdicts still accepted post-migration.
	for _, v := range []string{model.ReviewVerdictApproved, model.ReviewVerdictNeedsRevision, model.ReviewVerdictRejected} {
		if _, err := s.CreateReviewResult(ctx, model.CreateReviewResult{
			TaskID:       taskID,
			ReviewType:   model.ReviewTypeCode,
			Verdict:      v,
			FindingsJSON: `[]`,
		}); err != nil {
			t.Errorf("CreateReviewResult(verdict=%q): %v", v, err)
		}
	}

	_ = projectID
}

// TestMigrateV34ToV35_MigratesV34DBWithSeededRows proves that a database
// stamped at v34 with pre-existing review_results rows migrates to v35
// without data loss. Old rows survive the table rebuild; new escalated
// verdicts become writable post-migration.
func TestMigrateV34ToV35_MigratesV34DBWithSeededRows(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	// Seed FK prereqs then a review_result row, then stamp the DB
	// version back to 34 to simulate a pre-migration database.
	_, taskID := seedReviewResultPrereqs(t, s1)
	ctx := context.Background()
	preexisting, err := s1.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       taskID,
		ReviewType:   model.ReviewTypeDesign,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[{"severity":"info","message":"looks good"}]`,
	})
	if err != nil {
		t.Fatalf("seeding pre-existing review_result: %v", err)
	}

	// Stamp schema_version back to 34 and rebuild the review_results
	// table with the pre-v35 (narrower) verdict CHECK to faithfully
	// simulate a v34 DB. Without rebuilding the CHECK, the table would
	// already carry the v35-widened CHECK from createFreshSchema and
	// the migration test would be a tautology.
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=OFF: %v", err)
	}
	if _, err := s1.db.Exec(`ALTER TABLE review_results RENAME TO _rr_v34sim`); err != nil {
		t.Fatalf("renaming review_results: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE TABLE review_results (
		id            TEXT PRIMARY KEY,
		task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		release_id    TEXT,
		review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
		verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','rejected')),
		findings_json TEXT NOT NULL DEFAULT '[]',
		source_sha    TEXT NOT NULL DEFAULT '',
		reviewed_at   TEXT NOT NULL,
		created_at    TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("creating v34 review_results table: %v", err)
	}
	if _, err := s1.db.Exec(`INSERT INTO review_results (id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at)
		SELECT id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at FROM _rr_v34sim`); err != nil {
		t.Fatalf("copying review_results rows into v34 table: %v", err)
	}
	if _, err := s1.db.Exec(`DROP TABLE _rr_v34sim`); err != nil {
		t.Fatalf("dropping _rr_v34sim: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '34' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("stamping schema_version=34: %v", err)
	}
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=ON: %v", err)
	}
	_ = s1.Close()

	// Reopen — initSchema must run migrateV34ToV35.
	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v34 stamp should auto-migrate, got error: %v", err)
	}
	defer func() { _ = s2.Close() }()

	// Verify schema_version walked up to the current SchemaVersion (v34->v35
	// is the focus of this test, but the version walker advances through
	// every later migration step too — using the constant keeps this test
	// robust to future bumps without hard-coding the active version).
	var version string
	_ = s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version)
	if version != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema_version = %q, want %d", version, SchemaVersion)
	}

	// Verify the widened CHECK is now present in the DDL.
	var ddl string
	_ = s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&ddl)
	if !strings.Contains(ddl, "'escalate'") {
		t.Errorf("review_results DDL missing 'escalate' in widened CHECK: %s", ddl)
	}

	// Pre-existing row survived the rebuild.
	got, err := s2.GetReviewResult(context.Background(), preexisting.ID)
	if err != nil {
		t.Fatalf("GetReviewResult(preexisting): %v", err)
	}
	if got.Verdict != model.ReviewVerdictApproved {
		t.Errorf("preexisting verdict = %q, want %q", got.Verdict, model.ReviewVerdictApproved)
	}
	if got.FindingsJSON != `[{"severity":"info","message":"looks good"}]` {
		t.Errorf("preexisting findings_json lost data; got %q", got.FindingsJSON)
	}

	// Verdict='escalate' now succeeds.
	if _, err := s2.CreateReviewResult(context.Background(), model.CreateReviewResult{
		TaskID:       taskID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictEscalate,
		FindingsJSON: `[]`,
	}); err != nil {
		t.Errorf("CreateReviewResult(verdict=escalate) post-migration: %v", err)
	}
}

// TestMigrateV34ToV35_Idempotent proves that running the migration
// against an already-widened table is a no-op. Matches the v25->v26 /
// v26->v27 / v28->v29 idempotency contract: re-runs against a DB that
// already carries the post-migration shape must not error or churn.
func TestMigrateV34ToV35_Idempotent(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Capture the DDL pre-call.
	var beforeDDL string
	_ = s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&beforeDDL)

	// Run the migration directly in a transaction; it must see the
	// already-widened CHECK and return without rebuilding.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := migrateV34ToV35(tx); err != nil {
		t.Fatalf("migrateV34ToV35 on already-widened table: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Capture the DDL post-call and confirm it matches.
	var afterDDL string
	_ = s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&afterDDL)
	if beforeDDL != afterDDL {
		t.Errorf("DDL changed across idempotent migration:\nbefore: %s\nafter:  %s", beforeDDL, afterDDL)
	}
}

// TestMigrateV33ToV35_MultiStepWalker proves that a DB stamped at v33
// walks BOTH shifted plugin-only migration steps end-to-end: 33 -> 34
// (post-tx migrateTasksLifecycleConstraints adds locked_by and drops the
// status enum CHECK) AND 34 -> 35 (migrateV34ToV35 widens the
// review_results.verdict CHECK to include 'escalate').
//
// This regression test pins the chained migration path so a future
// refactor to the migration walker can't silently skip either step.
func TestMigrateV33ToV35_MultiStepWalker(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	// Stamp the DB at v33 so the walker has to traverse 33 -> 34
	// (post-tx work via migrateTasksLifecycleConstraints) -> 35
	// (migrateV34ToV35).
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = '33' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("stamping schema_version=33: %v", err)
	}
	_ = s1.Close()

	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() after v33 stamp should auto-migrate through the multi-step walker, got error: %v", err)
	}
	defer func() { _ = s2.Close() }()

	var version string
	_ = s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version)
	if version != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema_version after walking up from 33 = %q, want %d", version, SchemaVersion)
	}

	// Witness BOTH migration steps landed:
	// (a) v33->v34: tasks table carries the locked_by column
	var tasksDDL string
	_ = s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&tasksDDL)
	if !strings.Contains(tasksDDL, "locked_by") {
		t.Errorf("tasks DDL missing locked_by column after v33->v34: %s", tasksDDL)
	}
	// (b) v34->v35: review_results carries the widened verdict CHECK
	var rrDDL string
	_ = s2.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='review_results'`).Scan(&rrDDL)
	if !strings.Contains(rrDDL, "'escalate'") {
		t.Errorf("review_results DDL missing 'escalate' in widened CHECK after v34->v35: %s", rrDDL)
	}
}

// seedReviewResultPrereqs creates the minimum project + task rows
// required for a review_results FK insertion. Returns (projectID,
// taskID).
func seedReviewResultPrereqs(t *testing.T, s *SQLiteStore) (string, string) {
	t.Helper()
	ctx := context.Background()
	proj, err := s.CreateProject(ctx, model.CreateProject{Name: "test-project-" + t.Name()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	tk, err := s.CreateTask(ctx, model.CreateTask{
		ProjectID:   proj.ID,
		Title:       "test-task",
		Description: "seed for review_results FK",
		Priority:    "medium",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return proj.ID, tk.ID
}

// TestReviewResultsRoundTrip_PersistsReleaseIDAndSourceSHA proves an
// earlier fix end-to-end: a review_result inserted with non-empty
// ReleaseID + SourceSHA round-trips through the plugin-internal sqlite
// store. Previously these fields were silently dropped at INSERT time
// (the legacy 7-column INSERT/SELECT ignored release_id + source_sha
// even though the v28->v29 migration added the columns). This test is
// the floor of the release_shipped Q4 staleness check living on the
// plugin-internal store path.
func TestReviewResultsRoundTrip_PersistsReleaseIDAndSourceSHA(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	s, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	proj, taskID := seedReviewResultPrereqs(t, s)
	rel, err := s.CreateRelease(ctx, model.CreateRelease{ProjectID: proj, Name: "r1"})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}

	created, err := s.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       taskID,
		ReleaseID:    rel.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
		SourceSHA:    "sha-deadbeef",
	})
	if err != nil {
		t.Fatalf("CreateReviewResult: %v", err)
	}

	got, err := s.GetReviewResult(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetReviewResult: %v", err)
	}
	if got.ReleaseID != rel.ID {
		t.Errorf("ReleaseID = %q, want %q", got.ReleaseID, rel.ID)
	}
	if got.SourceSHA != "sha-deadbeef" {
		t.Errorf("SourceSHA = %q, want %q", got.SourceSHA, "sha-deadbeef")
	}

	// List with ReleaseID filter must return the row.
	results, err := s.ListReviewResults(ctx, storage.ReviewResultFilter{
		ReleaseID:  rel.ID,
		ReviewType: model.ReviewTypeCode,
	})
	if err != nil {
		t.Fatalf("ListReviewResults: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("ListReviewResults len = %d, want 1", len(results))
	}
	if results[0].SourceSHA != "sha-deadbeef" {
		t.Errorf("List[0].SourceSHA = %q, want %q", results[0].SourceSHA, "sha-deadbeef")
	}

	// Empty ReleaseID stays NULL — confirmed via a direct SQL probe.
	noRelease, err := s.CreateReviewResult(ctx, model.CreateReviewResult{
		TaskID:       taskID,
		ReviewType:   model.ReviewTypeDesign,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
	})
	if err != nil {
		t.Fatalf("CreateReviewResult(no release): %v", err)
	}
	var releaseIDIsNull bool
	_ = s.db.QueryRow(`SELECT release_id IS NULL FROM review_results WHERE id = ?`, noRelease.ID).Scan(&releaseIDIsNull)
	if !releaseIDIsNull {
		t.Errorf("expected release_id to be NULL for review without ReleaseID, was not")
	}

	// timestamps are sane.
	if time.Since(got.CreatedAt) > time.Minute {
		t.Errorf("CreatedAt too far from now: %v", got.CreatedAt)
	}
}
