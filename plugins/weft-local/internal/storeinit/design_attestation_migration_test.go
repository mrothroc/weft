package storeinit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const attestationFixtureTime = "2026-01-01T00:00:00.000000000Z"

func historicalAttestationFixture(t *testing.T) (string, string, *sql.DB) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v57.sql")
	if err != nil {
		t.Fatal(err)
	}
	reviewMigrationExec(t, db, string(ddl))
	reviewMigrationExec(t, db, `INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','historical fixture',?,?)`, attestationFixtureTime, attestationFixtureTime)
	return root, path, db
}

func seedHistoricalApproval(t *testing.T, db *sql.DB, id, status, designStatus, evidence string, review bool) {
	t.Helper()
	var completed any
	claimant := "author"
	var claimedAt any = attestationFixtureTime
	if status == "completed" {
		completed = attestationFixtureTime
		claimant = ""
		claimedAt = nil
	}
	reviewMigrationExec(t, db, `INSERT INTO tasks(id,project_id,title,status,claimed_by,claimed_at,completed_at,created_at,updated_at) VALUES(?,'project',?,?,?,?,?,?,?)`, id, id, status, claimant, claimedAt, completed, attestationFixtureTime, attestationFixtureTime)
	if designStatus != "" {
		reviewMigrationExec(t, db, `INSERT INTO designs(id,task_id,content,author,status,reviewed_at,created_at,updated_at) VALUES(?,?,'stored artifact','author',?,?,?,?)`, "design-"+id, id, designStatus, attestationFixtureTime, attestationFixtureTime, attestationFixtureTime)
	}
	if review {
		reviewMigrationExec(t, db, `INSERT INTO review_results(id,task_id,review_type,verdict,findings_json,reviewed_at,created_at,evidence_json) VALUES(?,?,'design','approved','[]',?,?,?)`, "review-"+id, id, attestationFixtureTime, attestationFixtureTime, evidence)
	}
}

func historicalStage(t *testing.T, db *sql.DB, task, id, to string) {
	t.Helper()
	reviewMigrationExec(t, db, `INSERT INTO task_status_log(id,task_id,from_status,to_status,changed_by,changed_at,reason) VALUES(?,?,'claimed',?,'author',?,'historical phase witness')`, id, task, to, attestationFixtureTime)
}

func TestOpenSQLite_DesignAttestationMigrationGrandfathersOnlyExistingInFlightApprovals(t *testing.T) {
	root, path, db := historicalAttestationFixture(t)
	for _, pair := range []struct{ id, state string }{{"ready", "ready_for_implementation"}, {"running", "in_progress"}, {"design-stage", "design_ready"}, {"design-claim", "claimed"}, {"finished", "completed"}} {
		seedHistoricalApproval(t, db, pair.id, pair.state, "approved", "", true)
		historicalStage(t, db, pair.id, "origin-"+pair.id, "needs_design")
	}
	queries := []string{
		`SELECT id,task_id,content,author,status,reviewed_at,created_at,updated_at FROM designs ORDER BY id`,
		`SELECT id,status,claimed_by,claimed_at,completed_at,created_at,updated_at FROM tasks ORDER BY id`,
		`SELECT id,task_id,review_type,verdict,findings_json,evidence_json,reviewed_at,created_at FROM review_results ORDER BY id`,
		`SELECT id,task_id,from_status,to_status,changed_by,changed_at,reason FROM task_status_log ORDER BY id`,
	}
	before := make([][][]any, len(queries))
	for i, query := range queries {
		before[i] = reviewMigrationRows(t, db, query)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	db = s.(interface{ DB() *sql.DB }).DB()
	for i, query := range queries {
		if strings.Contains(query, "FROM task_status_log") {
			query = strings.Replace(query, "ORDER BY id", "WHERE lifecycle_seq IS NULL ORDER BY id", 1)
		}
		if after := reviewMigrationRows(t, db, query); !reflect.DeepEqual(after, before[i]) {
			t.Fatalf("migration changed original rows for %s: before=%v after=%v", query, before[i], after)
		}
	}
	ctx := context.Background()
	reader := s.(storage.DesignApprovalGrandfatherReader)
	cutover, err := reader.GetDesignApprovalCutover(ctx)
	if err != nil || cutover.Mode != "upgrade" || cutover.EnrolledCount != 3 || cutover.SchemaVersion != 58 {
		t.Fatalf("cutover: %+v / %v", cutover, err)
	}
	for _, id := range []string{"ready", "running", "finished"} {
		got, err := reader.GetDesignApprovalGrandfather(ctx, id)
		if err != nil || got.TaskID != id || got.DesignID != "design-"+id || got.LegacyReviewID != "review-"+id ||
			got.ApprovalSource != model.DesignApprovalGrandfathered || got.DesignAuthor != "author" ||
			got.DesignRevision.DesignUpdatedAt != attestationFixtureTime || got.DesignRevision.ContentSHA != fmt.Sprintf("%x", sha256.Sum256([]byte("stored artifact"))) ||
			got.GrandfatheredAt != cutover.CreatedAt || got.TaskUpdatedAtAtCutover != attestationFixtureTime {
			t.Fatalf("grandfather fields lost: %+v / %v", got, err)
		}
	}
	for _, id := range []string{"design-stage", "design-claim"} {
		if _, err := reader.GetDesignApprovalGrandfather(ctx, id); !errors.Is(err, model.ErrNotFound) {
			t.Fatalf("not-yet-ready task enrolled: %s / %v", id, err)
		}
	}
	if rows := reviewMigrationRows(t, db, `SELECT id FROM design_review_attestations`); len(rows) != 0 {
		t.Fatalf("migration invented attestations: %v", rows)
	}
	// Persist a new structural receipt and a transaction-only evidence row after
	// upgrade. This is a storage round trip, not an approval-command substitute.
	design, err := s.GetDesignByTaskID(ctx, "design-stage")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: design.TaskID, ReviewType: "design", Verdict: "structural_precondition_passed", FindingsJSON: "[]", EvidenceJSON: `{"kind":"design_structural_review","version":1}`})
	if err != nil {
		t.Fatal(err)
	}
	input := model.DesignAttestation{ID: "new-evidence", TaskID: design.TaskID, DesignID: design.ID, StructuralReviewID: receipt.ID, ReviewerID: "reviewer", ReviewerKind: "human", Verdict: "APPROVED", DesignAuthor: "author", TaskClaimant: "author",
		DesignRevision: model.DesignRevision{ContentSHA: fmt.Sprintf("%x", sha256.Sum256([]byte(design.Content))), DesignUpdatedAt: timefmt.Format(design.UpdatedAt)}, AppliedDesignUpdatedAt: timefmt.Format(design.UpdatedAt)}
	if err := s.(storage.DesignAttestationTransactionStore).WithDesignAttestationTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.DesignAttestationWriter).CreateDesignAttestation(ctx, input)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	for open := 0; open < 2; open++ {
		s, err = OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		reader = s.(storage.DesignApprovalGrandfatherReader)
		again, err := reader.GetDesignApprovalCutover(ctx)
		if err != nil || !reflect.DeepEqual(again, cutover) {
			t.Fatalf("reopen refreshed enrollment: %+v / %v", again, err)
		}
		attestation, err := s.(storage.DesignAttestationReader).GetDesignAttestation(ctx, input.ID)
		if err != nil || attestation.ReviewerKind != "human" || attestation.ReviewerID != input.ReviewerID || attestation.Findings == nil || len(attestation.Findings) != 0 {
			t.Fatalf("new evidence unreadable after upgrade/reopen: %+v / %v", attestation, err)
		}
		closeStore(t, s)
	}
}

func TestOpenSQLite_DesignAttestationMigrationEligibilityMatrix(t *testing.T) {
	cases := []struct {
		name, state, design, evidence string
		stages                        []string
		review, eligible              bool
	}{
		{"ready", "ready_for_implementation", "approved", "", nil, true, true},
		{"running", "in_progress", "approved", "", nil, true, true},
		{"verified", "verified", "approved", "", nil, true, true},
		{"reviewing", "reviewing", "approved", "", nil, true, true},
		{"completed", "completed", "approved", "", nil, true, true},
		{"claimed-after-ready", "claimed", "approved", "", []string{"needs_design", "ready_for_implementation"}, true, true},
		{"claimed-design", "claimed", "approved", "", []string{"needs_design"}, true, false},
		{"blocked-after-work", "blocked", "approved", "", []string{"in_progress"}, true, true},
		{"blocked-no-history", "blocked", "approved", "", nil, true, false},
		{"human-after-work", "waiting_for_human", "approved", "", []string{"verified"}, true, true},
		{"human-no-history", "waiting_for_human", "approved", "", nil, true, false},
		{"escalated-design", "escalated", "approved", "", []string{"design_ready"}, true, false},
		{"escalated-work", "escalated", "approved", "", []string{"reviewing"}, true, true},
		{"reset", "claimed", "approved", "", []string{"ready_for_implementation", "todo", "needs_design"}, true, false},
		{"todo", "todo", "approved", "", nil, true, false},
		{"needs-design", "needs_design", "approved", "", nil, true, false},
		{"design-ready", "design_ready", "approved", "", nil, true, false},
		{"cancelled", "cancelled", "approved", "", []string{"in_progress"}, true, false},
		{"unknown", "custom-working", "approved", "", nil, true, false},
		{"no-design", "ready_for_implementation", "", "", nil, true, false},
		{"draft-design", "in_progress", "draft", "", nil, true, false},
		{"no-review", "in_progress", "approved", "", nil, false, false},
		{"typed-structural", "in_progress", "approved", `{"kind":"design_structural_review"}`, nil, true, false},
		{"typed-override", "in_progress", "approved", `{"kind":"design_operator_override"}`, nil, true, false},
		{"typed-unknown", "in_progress", "approved", `{"kind":"future_receipt"}`, nil, true, false},
		{"generic-metadata", "in_progress", "approved", `{"score":1}`, nil, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, path, db := historicalAttestationFixture(t)
			seedHistoricalApproval(t, db, "task", tc.state, tc.design, tc.evidence, tc.review)
			for i, stage := range tc.stages {
				historicalStage(t, db, "task", fmt.Sprintf("log-%d", i), stage)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer closeStore(t, s)
			got, err := s.(storage.DesignApprovalGrandfatherReader).GetDesignApprovalGrandfather(context.Background(), "task")
			if tc.eligible && (err != nil || got == nil) {
				t.Fatalf("eligible historical approval lost: %+v / %v", got, err)
			}
			if !tc.eligible && !errors.Is(err, model.ErrNotFound) {
				t.Fatalf("ineligible approval grandfathered: %+v / %v", got, err)
			}
		})
	}
}

func TestOpenSQLite_DesignAttestationMigrationRollback(t *testing.T) {
	root, path, db := historicalAttestationFixture(t)
	seedHistoricalApproval(t, db, "a-valid", "in_progress", "approved", "", true)
	seedHistoricalApproval(t, db, "z-corrupt", "in_progress", "approved", "{broken", true)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSQLite(path, root, false)
	if s != nil || err == nil || !strings.Contains(err.Error(), "legacy design approval") {
		t.Fatalf("corrupt candidate must abort after earlier insertion: %v / %v", s, err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version string
	if err := db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != "57" {
		t.Fatalf("failed cutover advanced schema: %s / %v", version, err)
	}
	if rows := reviewMigrationRows(t, db, `SELECT name FROM sqlite_master WHERE name IN ('design_review_attestations','design_approval_grandfathers')`); len(rows) != 0 {
		t.Fatalf("failed cutover left new tables: %v", rows)
	}
	if rows := reviewMigrationRows(t, db, `SELECT key FROM _weft_meta WHERE key='design_attestation_cutover_v58'`); len(rows) != 0 {
		t.Fatalf("failed cutover left metadata: %v", rows)
	}
	reviewMigrationExec(t, db, `UPDATE review_results SET evidence_json='' WHERE task_id='z-corrupt'`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, s)
	cutover, err := s.(storage.DesignApprovalGrandfatherReader).GetDesignApprovalCutover(context.Background())
	if err != nil || cutover.EnrolledCount != 2 {
		t.Fatalf("repaired upgrade did not enroll once: %+v / %v", cutover, err)
	}
}

func TestOpenSQLite_DesignAttestationFreshAndUpgradeNeverReenroll(t *testing.T) {
	ctx := context.Background()
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh=%t", fresh), func(t *testing.T) {
			root, path, db := historicalAttestationFixture(t)
			if fresh {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else {
				seedHistoricalApproval(t, db, "task", "design_ready", "approved", "", true)
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			s, err := OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			db = s.(interface{ DB() *sql.DB }).DB()
			cutover, err := s.(storage.DesignApprovalGrandfatherReader).GetDesignApprovalCutover(ctx)
			if err != nil || (fresh && cutover.Mode != "fresh") || (!fresh && cutover.Mode != "upgrade") || cutover.EnrolledCount != 0 {
				t.Fatalf("wrong fresh/upgrade marker: %+v / %v", cutover, err)
			}
			if fresh {
				reviewMigrationExec(t, db, `INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','fresh fixture',?,?)`, attestationFixtureTime, attestationFixtureTime)
				seedHistoricalApproval(t, db, "task", "in_progress", "approved", "", true)
			} else {
				reviewMigrationExec(t, db, `UPDATE tasks SET status='in_progress' WHERE id='task'`)
			}
			closeStore(t, s)
			s, err = OpenSQLite(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer closeStore(t, s)
			again, err := s.(storage.DesignApprovalGrandfatherReader).GetDesignApprovalCutover(ctx)
			if err != nil || !reflect.DeepEqual(again, cutover) {
				t.Fatalf("reopen rewrote cutover: %+v / %v", again, err)
			}
			if _, err := s.(storage.DesignApprovalGrandfatherReader).GetDesignApprovalGrandfather(ctx, "task"); !errors.Is(err, model.ErrNotFound) {
				t.Fatalf("post-cutover state/approval enrolled: %v", err)
			}
		})
	}
}
