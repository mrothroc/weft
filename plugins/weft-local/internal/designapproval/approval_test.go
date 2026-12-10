package designapproval_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/timefmt"
	approval "wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func approvalStore(t *testing.T) *sqlite.SQLiteStore {
	t.Helper()
	root := t.TempDir()
	s, err := sqlite.New(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func draftArtifact(t *testing.T, s *sqlite.SQLiteStore) *model.Design {
	t.Helper()
	ctx := context.Background()
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "approval reader"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: p.ID, Title: "approval reader"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.CreateDesign(ctx, model.CreateDesign{TaskID: task.ID, Content: "stored prose", Author: "author"})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// This reader-boundary fixture represents already adjudicated storage facts.
// It does not exercise or replace the normal review/attest command tests.
func persistedAttestationFacts(t *testing.T, s *sqlite.SQLiteStore) (*model.Design, model.DesignAttestation) {
	t.Helper()
	ctx := context.Background()
	design := draftArtifact(t, s)
	r := pluginreview.StructuralDesignReceipt{Kind: "design_structural_review", Version: 1, DesignID: design.ID,
		DesignUpdatedAt: timefmt.Format(design.UpdatedAt), ContentSHA: pluginreview.DesignContentSHA(design.Content),
		StructuralDesignReviewResult: &pluginreview.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: pluginreview.StructuralPreconditionPassed,
			ChecksRun: []string{"fixture-check"}, CheckResults: []pluginreview.StructuralCheck{{Name: "fixture-check", Completed: true}}, Findings: []pluginreview.Finding{}}}
	evidence, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: design.TaskID, ReviewType: "design", Verdict: "structural_precondition_passed", FindingsJSON: "[]", EvidenceJSON: string(evidence)})
	if err != nil {
		t.Fatal(err)
	}
	status := "approved"
	err = s.WithTx(ctx, func(tx storage.Store) error {
		var err error
		design, err = tx.(storage.HistoricalDesignWriter).RestoreHistoricalDesign(ctx, design.ID, model.UpdateDesign{Status: &status})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	attestation := model.DesignAttestation{ID: "attestation", TaskID: design.TaskID, DesignID: design.ID, StructuralReviewID: receipt.ID,
		ReviewerID: "reviewer", ReviewerKind: "agent", Verdict: "APPROVED", DesignAuthor: "author", TaskClaimant: "author",
		DesignRevision: model.DesignRevision{ContentSHA: r.ContentSHA, DesignUpdatedAt: r.DesignUpdatedAt}, AppliedDesignUpdatedAt: timefmt.Format(design.UpdatedAt)}
	if err := s.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.DesignAttestationWriter).CreateDesignAttestation(ctx, attestation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return design, attestation
}

func TestResolveCurrent_StoredAttestationAndStaleRevision(t *testing.T) {
	s := approvalStore(t)
	design, expected := persistedAttestationFacts(t, s)
	ctx := context.Background()
	got, err := approval.ResolveCurrent(ctx, approval.PortsFromStore(s), design.TaskID)
	if err != nil || !got.ApprovalValid || got.ApprovalSource != model.DesignApprovalAttestation || got.Attestation.ID != expected.ID {
		t.Fatalf("current independent evidence refused: %+v / %v", got, err)
	}
	// Approval's own status timestamp differs from the reviewed revision.
	if got.DesignRevision.DesignUpdatedAt != got.Attestation.AppliedDesignUpdatedAt ||
		got.ApprovalRevision() == nil || *got.ApprovalRevision() != expected.DesignRevision || got.DesignRevision == expected.DesignRevision {
		t.Fatal("expected distinct current and reviewed revisions")
	}
	for _, content := range []string{design.Content, "new prose", design.Content} {
		if _, err := s.UpdateDesign(ctx, design.ID, model.UpdateDesign{Content: &content}); err != nil {
			t.Fatal(err)
		}
		// A retained manual status writer must not resurrect stale attestation
		// permission by marking the replacement approved again.
		if _, err := s.DB().Exec(`UPDATE designs SET status='approved' WHERE id=?`, design.ID); err != nil {
			t.Fatal(err)
		}
		got, err = approval.ResolveCurrent(ctx, approval.PortsFromStore(s), design.TaskID)
		if err != nil || got.ApprovalValid || got.Rule != "design_revision_mismatch" {
			t.Fatalf("old revision accepted after replacement: %+v / %v", got, err)
		}
	}
}

func TestResolveCurrent_RejectsUnenrolledLegacyStructuralAndOverride(t *testing.T) {
	for _, tc := range []struct{ name, evidence, source, rule string }{
		{"legacy", "", "legacy_or_manual", "approved_design_required"},
		{"structural", `{"kind":"design_structural_review"}`, "structural", "approved_design_required"},
		{"override", `{"kind":"design_operator_override"}`, "operator_override", "operator_override_requires_audit_validation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := approvalStore(t)
			design := draftArtifact(t, s)
			if _, err := s.CreateReviewResult(context.Background(), model.CreateReviewResult{TaskID: design.TaskID, ReviewType: "design", Verdict: "approved", FindingsJSON: "[]", EvidenceJSON: tc.evidence}); err != nil {
				t.Fatal(err)
			}
			got, err := approval.ResolveCurrent(context.Background(), approval.PortsFromStore(s), design.TaskID)
			if err != nil || got.ApprovalValid || got.ApprovalSource != tc.source || got.Rule != tc.rule {
				t.Fatalf("unsupported evidence authorized work: %+v / %v", got, err)
			}
		})
	}
}

func TestResolveCurrent_GrandfatherBothCutoverArmsAndReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v57.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(string(ddl))
	stamp := "2026-01-01T00:00:00.000000000Z"
	exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','historical approval',?,?)`, stamp, stamp)
	for _, pair := range []struct{ id, state string }{{"ready", "ready_for_implementation"}, {"design", "design_ready"}} {
		exec(`INSERT INTO tasks(id,project_id,title,status,created_at,updated_at) VALUES(?,'project','historical task',?,?,?)`, pair.id, pair.state, stamp, stamp)
		exec(`INSERT INTO designs(id,task_id,content,status,author,created_at,updated_at) VALUES(?,?,'old prose','approved','',?,?)`, "design-"+pair.id, pair.id, stamp, stamp)
		exec(`INSERT INTO review_results(id,task_id,review_type,verdict,findings_json,reviewed_at,created_at) VALUES(?,?,'design','approved','[]',?,?)`, "review-"+pair.id, pair.id, stamp, stamp)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	ready, err := approval.ResolveCurrent(ctx, approval.PortsFromStore(s), "ready")
	if err != nil || !ready.ApprovalValid || ready.ApprovalSource != model.DesignApprovalGrandfathered || ready.Attestation != nil || ready.LegacyGrandfather.DesignAuthor != "" {
		t.Fatalf("migration grant/unknown legacy author lost: %+v / %v", ready, err)
	}
	design, err := approval.ResolveCurrent(ctx, approval.PortsFromStore(s), "design")
	if err != nil || design.ApprovalValid || design.ApprovalSource != "legacy_or_manual" {
		t.Fatalf("not-yet-ready old approval accepted: %+v / %v", design, err)
	}
	content := "old prose"
	if _, err := s.UpdateDesign(ctx, "design-ready", model.UpdateDesign{Content: &content}); err != nil {
		t.Fatal(err)
	}
	ready, err = approval.ResolveCurrent(ctx, approval.PortsFromStore(s), "ready")
	if err != nil || ready.ApprovalValid || ready.Rule != "design_revision_mismatch" || ready.ApprovalSource != model.DesignApprovalGrandfathered {
		t.Fatalf("grandfather accepted same-byte new revision: %+v / %v", ready, err)
	}
}

func TestRequireIndependence_SeparateRules(t *testing.T) {
	for _, tc := range []struct{ reviewer, author, claimant, rule string }{
		{" author ", "author", "", "reviewer_not_design_author"},
		{"claimant", "author", " claimant ", "reviewer_not_task_claimant"},
		{"reviewer", "", "", "design_author_required"},
		{"Author", "author", "", ""},
		{"reviewer", "author", "claimant", ""},
	} {
		err := approval.RequireIndependence(tc.reviewer, tc.author, tc.claimant)
		if tc.rule == "" && err != nil {
			t.Fatal(err)
		}
		if tc.rule != "" {
			var refusal *approval.Refusal
			if !errors.As(err, &refusal) || refusal.Rule != tc.rule {
				t.Fatalf("independence rule not enforced: expected=%s err=%v", tc.rule, err)
			}
		}
	}
}

type brokenAttestationReader struct {
	*sqlite.SQLiteStore
	err error
}

func (r *brokenAttestationReader) GetLatestDesignAttestation(context.Context, string) (*model.DesignAttestation, error) {
	return nil, r.err
}

func TestResolveCurrent_ReadFailuresNeverBecomeApproval(t *testing.T) {
	s := approvalStore(t)
	design, _ := persistedAttestationFacts(t, s)
	failure := errors.New("read failed")
	got, err := approval.ResolveCurrent(context.Background(), approval.PortsFromStore(&brokenAttestationReader{SQLiteStore: s, err: failure}), design.TaskID)
	if !errors.Is(err, failure) || got.ApprovalValid {
		t.Fatalf("read failure became permission: %+v / %v", got, err)
	}
	got, err = approval.ResolveCurrent(context.Background(), approval.PortsFromStore(&brokenAttestationReader{SQLiteStore: s}), design.TaskID)
	if err == nil || got.ApprovalValid {
		t.Fatalf("nil/nil storage result became permission: %+v / %v", got, err)
	}
	var absent *brokenAttestationReader
	if got, err := approval.ResolveCurrent(context.Background(), approval.PortsFromStore(absent), design.TaskID); err == nil || got.ApprovalValid {
		t.Fatalf("typed nil store did not fail closed: %+v / %v", got, err)
	}
}

func TestResolveCurrentMissingPortsFailClosed(t *testing.T) {
	store := approvalStore(t)
	design, _ := persistedAttestationFacts(t, store)
	for _, missing := range []string{"designs", "attestations", "reviews", "grandfathers"} {
		t.Run(missing, func(t *testing.T) {
			ports := approval.PortsFromStore(store)
			switch missing {
			case "designs":
				ports.Designs = nil
			case "attestations":
				ports.Attestations = nil
			case "reviews":
				ports.Reviews = nil
			case "grandfathers":
				ports.Grandfathers = nil
			}
			got, err := approval.ResolveCurrent(context.Background(), ports, design.TaskID)
			if !errors.Is(err, model.ErrServiceUnavailable) || got.ApprovalValid {
				t.Fatalf("missing %s became permission: %+v / %v", missing, got, err)
			}
		})
	}
}
