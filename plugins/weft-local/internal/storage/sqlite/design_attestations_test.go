package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func attestationArtifacts(t *testing.T, s *SQLiteStore) (*model.Design, *model.ReviewResult) {
	t.Helper()
	ctx := context.Background()
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "attestation fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: p.ID, Title: "design task"})
	if err != nil {
		t.Fatal(err)
	}
	design, err := s.CreateDesign(ctx, model.CreateDesign{TaskID: task.ID, Author: "author", Content: "exact artifact bytes"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pluginreview.StructuralDesignReceipt{Kind: "design_structural_review", Version: 1, DesignID: design.ID, DesignUpdatedAt: timefmt.Format(design.UpdatedAt), ContentSHA: pluginreview.DesignContentSHA(design.Content), StructuralDesignReviewResult: &pluginreview.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: pluginreview.StructuralPreconditionPassed, ChecksRun: []string{"fixture"}, CheckResults: []pluginreview.StructuralCheck{{Name: "fixture", Completed: true}}, Findings: []pluginreview.Finding{}}})
	if err != nil {
		t.Fatal(err)
	}
	evidence := string(raw)

	receipt, err := s.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: task.ID, ReviewType: "design", Verdict: "structural_precondition_passed", FindingsJSON: "[]", EvidenceJSON: evidence})
	if err != nil {
		t.Fatal(err)
	}
	return design, receipt
}

func attestationStorageInput(design *model.Design, receipt *model.ReviewResult, id, verdict string) model.DesignAttestation {
	return model.DesignAttestation{ID: id, TaskID: design.TaskID, DesignID: design.ID, StructuralReviewID: receipt.ID,
		ReviewerID: "independent", ReviewerKind: "agent", Verdict: verdict, Findings: []pluginreview.Finding{{Message: "reviewed", Severity: "INFO"}},
		DesignRevision:         model.DesignRevision{ContentSHA: fmt.Sprintf("%x", sha256.Sum256([]byte(design.Content))), DesignUpdatedAt: timefmt.Format(design.UpdatedAt)},
		AppliedDesignUpdatedAt: timefmt.Format(design.UpdatedAt), DesignAuthor: design.Author, TaskClaimant: "claimant"}
}

func TestDesignAttestationStorage_RoundTripOrderingAndConstraints(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	design, receipt := attestationArtifacts(t, s)
	if _, exposed := any(s).(storage.DesignAttestationWriter); exposed {
		t.Fatal("root store must not expose an attestation writer")
	}
	var want *model.DesignAttestation
	for _, entry := range []struct{ id, verdict string }{{"z-first", model.DesignAttestationNeedsRevision}, {"a-second", model.DesignAttestationApproved}} {
		input := attestationStorageInput(design, receipt, entry.id, entry.verdict)
		if err := s.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
			var err error
			want, err = tx.(storage.DesignAttestationWriter).CreateDesignAttestation(ctx, input)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetDesignAttestation(ctx, input.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("attestation fields lost: got=%+v want=%+v err=%v", got, want, err)
		}
	}
	latest, err := s.GetLatestDesignAttestation(ctx, design.ID)
	if err != nil || latest.ID != "a-second" {
		t.Fatalf("latest must use insertion sequence, not opaque ID: %+v / %v", latest, err)
	}
	page, err := s.ListDesignAttestations(ctx, storage.DesignAttestationFilter{TaskID: design.TaskID, Limit: 1, Offset: 1})
	if err != nil || len(page) != 1 || page[0].ID != "z-first" {
		t.Fatalf("scoped pagination: %+v / %v", page, err)
	}
	if _, err := s.ListDesignAttestations(ctx, storage.DesignAttestationFilter{}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("unscoped list admitted: %v", err)
	}
	for _, id := range []string{"", "missing"} {
		_, err := s.GetDesignAttestation(ctx, id)
		if err == nil {
			t.Fatalf("missing/blank evidence ID admitted: %q", id)
		}
	}
	err = s.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.DesignAttestationWriter).CreateDesignAttestation(ctx, attestationStorageInput(design, receipt, "duplicate-approval", model.DesignAttestationApproved))
		return err
	})
	if !errors.Is(err, model.ErrConflict) {
		t.Fatalf("approved revision uniqueness lost: %v", err)
	}
	if _, err := s.GetDesignAttestation(ctx, "duplicate-approval"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("failed insertion persisted: %v", err)
	}
}

func TestDesignAttestationStorage_TransactionRollbackAndDecodeErrors(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	design, receipt := attestationArtifacts(t, s)
	failure := errors.New("abort after insertion")
	err := s.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
		if _, err := tx.(storage.DesignAttestationWriter).CreateDesignAttestation(ctx, attestationStorageInput(design, receipt, "rolled-back", model.DesignAttestationApproved)); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, err := s.GetLatestDesignAttestation(ctx, design.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("rollback left evidence: %v", err)
	}
	if err := s.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.DesignAttestationWriter).CreateDesignAttestation(ctx, attestationStorageInput(design, receipt, "corrupt", model.DesignAttestationApproved))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE design_review_attestations SET findings_json='null' WHERE id='corrupt'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetDesignAttestation(ctx, "corrupt"); err == nil || errors.Is(err, model.ErrNotFound) {
		t.Fatalf("corrupt evidence hidden as absence: %v", err)
	}
}

func TestDesignAttestationContext_LatestStructuralAttemptAndCycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	design, receipt := attestationArtifacts(t, s)
	input := attestationStorageInput(design, receipt, "unused", model.DesignAttestationApproved)
	later, err := s.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: design.TaskID, ReviewType: "design", Verdict: "unable_to_evaluate", FindingsJSON: "[]", EvidenceJSON: receipt.EvidenceJSON})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE review_results SET created_at='2020-01-01T00:00:00.000000000Z' WHERE id=?`, later.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetLatestStructuralDesignReview(ctx, design.ID, input.DesignRevision)
	if err != nil || got.ID != later.ID || got.Verdict != "unable_to_evaluate" {
		t.Fatalf("latest failed attempt must supersede earlier pass: %+v / %v", got, err)
	}
	stale := input.DesignRevision
	stale.ContentSHA = fmt.Sprintf("%x", sha256.Sum256([]byte("other")))
	if _, err := s.GetLatestStructuralDesignReview(ctx, design.ID, stale); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("another revision matched: %v", err)
	}
	for i, status := range []string{"needs_design", "in_progress", "needs_design"} {
		if _, err := s.CreateStatusTransition(ctx, model.CreateStatusTransition{TaskID: design.TaskID, FromStatus: "claimed", ToStatus: status, ChangedBy: "author", Reason: "history fixture"}); err != nil {
			t.Fatal(err)
		}
		cycle, err := s.GetDesignCycleState(ctx, design.TaskID)
		if err != nil || !cycle.HasDesignOrigin || cycle.ImplementationStarted != (i == 1) {
			t.Fatalf("cycle ordering: %+v / %v", cycle, err)
		}
	}
}

// cutoverSnapshot reads named storage columns without decoding or rewriting the
// marker, so comparison detects even changes to its original JSON formatting.
func cutoverSnapshot(t *testing.T, s *SQLiteStore) (string, string) {
	t.Helper()
	var marker string
	if err := s.DB().QueryRow(`SELECT value FROM _weft_meta WHERE key=?`, designApprovalCutoverKey).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	rows, err := s.DB().Query(`SELECT task_id,design_id,approval_source,cutover_schema_version,legacy_review_id,design_content_sha,design_updated_at,design_author,task_status_at_cutover,task_updated_at_at_cutover,qualified_stage_log_id,grandfathered_at FROM design_approval_grandfathers ORDER BY task_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var records [][]any
	for rows.Next() {
		values := make([]any, 12)
		dest := make([]any, 12)
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		records = append(records, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	return marker, string(raw)
}

func TestDesignApprovalCutoverReopenPreservesSnapshot(t *testing.T) {
	for _, arm := range []string{"fresh", "upgrade", "host_stamped_fresh", "host_stamped_upgrade"} {
		t.Run(arm, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "reopen.db")
			upgrade := arm == "upgrade" || arm == "host_stamped_upgrade"
			var db *sql.DB
			var s *SQLiteStore
			var err error
			if upgrade {
				db, err = sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				ddl, err := os.ReadFile("testdata/schema_v57.sql")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(string(ddl)); err != nil {
					t.Fatal(err)
				}
			} else {
				s, err = New(path, root, false)
				if err != nil {
					t.Fatal(err)
				}
				db = s.DB()
			}
			stamp := "2026-01-01T00:00:00.000000000Z"
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('cutover-project','reopen fixture',?,?)`, stamp, stamp)
			for _, pair := range []struct{ id, status string }{{"cutover-ready", "ready_for_implementation"}, {"cutover-later", "design_ready"}} {
				exec(`INSERT INTO tasks(id,project_id,title,status,created_at,updated_at) VALUES(?,'cutover-project','legacy design',?,?,?)`, pair.id, pair.status, stamp, stamp)
				exec(`INSERT INTO designs(id,task_id,content,status,author,created_at,updated_at) VALUES(?,?,'legacy design content','approved','author',?,?)`, "design-"+pair.id, pair.id, stamp, stamp)
				exec(`INSERT INTO review_results(id,task_id,review_type,verdict,findings_json,reviewed_at,created_at) VALUES(?,?,'design','approved','[]',?,?)`, "review-"+pair.id, pair.id, stamp, stamp)
			}
			if upgrade {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = New(path, root, false)
				if err != nil {
					t.Fatal(err)
				}
				db = s.DB()
			}
			marker, rows := cutoverSnapshot(t, s)
			var count int
			if err := db.QueryRow(`SELECT count(*) FROM design_approval_grandfathers`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			expected := 0
			if upgrade {
				expected = 1
			}
			if count != expected {
				t.Fatalf("enrollment count=%d want=%d", count, expected)
			}
			// This candidate becomes eligible only after the persisted cutover.
			exec(`UPDATE tasks SET status='ready_for_implementation' WHERE id='cutover-later'`)
			if arm == "host_stamped_fresh" || arm == "host_stamped_upgrade" {
				exec(`UPDATE _weft_meta SET value='57' WHERE key='schema_version'`)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			for reopen := 0; reopen < 2; reopen++ {
				s, err = New(path, root, false)
				if err != nil {
					t.Fatalf("reopen %d: %v", reopen+1, err)
				}
				currentMarker, currentRows := cutoverSnapshot(t, s)
				if currentMarker != marker || currentRows != rows {
					t.Fatalf("cutover changed on reopen %d: marker=%q rows=%s", reopen+1, currentMarker, currentRows)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
