package weftlocal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func handlerAttestationFixture(t *testing.T, lazy bool) (*Plugin, map[string]any, *model.Design) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	var p *Plugin
	var err error
	if lazy {
		p, err = New(initializeLazyStoreRoot(t, root), WithProjectRoot(root))
	} else {
		store, e := sqlite.New(filepath.Join(root, "sdlc.db"), root, false)
		if e != nil {
			t.Fatal(e)
		}
		p, err = New("", WithStore(store), WithProjectRoot(root))
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	taskID := createTaskForDesignReviewFindings(t, p, context.Background())
	if _, err := p.services.entity.Tasks.TransitionTask(context.Background(), taskID, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, ChangedBy: "author"}); err != nil {
		t.Fatal(err)
	}
	raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "store", "task_id": taskID, "agent_id": "author"}, approvedDesignReviewContent(t))))
	if err != nil {
		t.Fatal(err)
	}
	var design model.Design
	if err := json.Unmarshal(raw, &design); err != nil {
		t.Fatal(err)
	}
	raw, err = p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": "review", "task_id": taskID}))
	if err != nil {
		t.Fatal(err)
	}
	var review map[string]any
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	receipt, ok := review["structural_review_id"].(string)
	if !ok || receipt == "" || review["design_revision"] == nil {
		t.Fatalf("review did not return revision binding: %s", raw)
	}
	task, err := p.services.entity.Tasks.Get(context.Background(), taskID)
	if err != nil || task.Status == model.TaskStatusReadyForImplementation {
		t.Fatalf("structural review granted readiness: %+v %v", task, err)
	}
	return p, map[string]any{"action": "attest", "task_id": taskID, "structural_review_id": receipt, "reviewer_id": "reviewer", "reviewer_kind": "human", "verdict": "APPROVED"}, &design
}
func assertAttestProtocol(t *testing.T, err error, code, rule string) {
	t.Helper()
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != code || (rule != "" && protocol.Details["rule"] != rule) {
		t.Fatalf("want %s/%s, got %v", code, rule, err)
	}
}
func TestDesignAttestMCP_RealAndLazyReadback(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		t.Run(map[bool]string{false: "concrete", true: "lazy"}[lazy], func(t *testing.T) {
			p, c, design := handlerAttestationFixture(t, lazy)
			for _, action := range []string{"status", "get_by_task"} {
				raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": action, "task_id": design.TaskID}))
				if err != nil {
					t.Fatal(err)
				}
				var got map[string]any
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if got["approval_valid"] != false || got["approval_source"] != "structural" || got["structural_review"] == nil || got["attestation"] != nil {
					t.Fatalf("structural permission confused: %s", raw)
				}
			}
			c["reviewer_id"] = "author"
			_, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
			assertAttestProtocol(t, err, "FORBIDDEN", "reviewer_not_design_author")
			c["reviewer_id"] = "reviewer"
			raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				service.DesignAttestationResult
				DesignRevision   model.DesignRevision `json:"design_revision"`
				ApprovalRevision model.DesignRevision `json:"approval_revision"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			if out.Task.Status != model.TaskStatusReadyForImplementation || out.Design.Status != "approved" || out.Attestation.StructuralReviewID != c["structural_review_id"] || out.Attestation.Findings == nil || len(out.Attestation.Findings) != 0 {
				t.Fatalf("attest contract: %s", raw)
			}
			if out.ApprovalRevision != out.Attestation.DesignRevision || out.DesignRevision.ContentSHA != out.ApprovalRevision.ContentSHA ||
				out.DesignRevision.DesignUpdatedAt != timefmt.Format(out.Design.UpdatedAt) || out.DesignRevision == out.ApprovalRevision {
				t.Fatal("attest did not distinguish the current design from the reviewed revision")
			}
			for _, action := range []string{"status", "get_by_task"} {
				raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": action, "task_id": design.TaskID}))
				if err != nil {
					t.Fatal(err)
				}
				var got struct {
					ApprovalSource   string                   `json:"approval_source"`
					ApprovalValid    bool                     `json:"approval_valid"`
					Attestation      *model.DesignAttestation `json:"attestation"`
					StructuralReview struct {
						ID               string               `json:"structural_review_id"`
						ReviewedRevision model.DesignRevision `json:"reviewed_revision"`
					} `json:"structural_review"`
				}
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				if !got.ApprovalValid || got.ApprovalSource != "design_review_attestation" || !reflect.DeepEqual(got.Attestation, out.Attestation) ||
					got.StructuralReview.ID != c["structural_review_id"] || got.StructuralReview.ReviewedRevision != out.ApprovalRevision {
					t.Fatalf("lost persisted evidence: %s", raw)
				}
			}
			raw, err = p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"idempotent":true`) {
				t.Fatalf("retry not idempotent: %s", raw)
			}
		})
	}
}

func TestDesignRevisionReadbackAfterEdit(t *testing.T) {
	p, attest, design := handlerAttestationFixture(t, false)
	call := func(t *testing.T, params map[string]any, out any) {
		t.Helper()
		raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, params))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}
	var approved service.DesignAttestationResult
	call(t, attest, &approved)
	if approved.Attestation == nil || approved.Attestation.Verdict != model.DesignAttestationApproved {
		t.Fatal("expected recorded approval")
	}
	approvedRevision := approved.Attestation.DesignRevision
	content := testfixture.CanonicalDesign(designAuthorTestContent)
	type readback struct {
		model.Design
		DesignRevision   model.DesignRevision `json:"design_revision"`
		ApprovalRevision model.DesignRevision `json:"approval_revision"`
		ApprovalValid    *bool                `json:"approval_valid"`
	}
	var updated readback
	call(t, testfixture.DesignInput(map[string]any{"action": "update", "design_id": design.ID}, content), &updated)
	want := model.DesignRevision{ContentSHA: pluginreview.DesignContentSHA(content), DesignUpdatedAt: timefmt.Format(updated.UpdatedAt)}
	if updated.UpdatedAt.IsZero() || updated.Content != content || want == approvedRevision {
		t.Fatal("expected the update to store a new revision")
	}
	check := func(t *testing.T, got readback) {
		t.Helper()
		if got.DesignRevision != want {
			t.Errorf("design_revision = %+v, want current revision %+v", got.DesignRevision, want)
		}
		if got.ApprovalRevision != approvedRevision {
			t.Errorf("approval_revision = %+v, want approved revision %+v", got.ApprovalRevision, approvedRevision)
		}
		if got.ApprovalValid == nil || *got.ApprovalValid {
			t.Error("approval_valid must be false after editing the design")
		}
	}
	t.Run("update", func(t *testing.T) { check(t, updated) })
	for _, action := range []string{"get", "list", "get_by_task", "status"} {
		t.Run(action, func(t *testing.T) {
			var got readback
			switch action {
			case "get":
				call(t, map[string]any{"action": action, "design_id": design.ID}, &got)
			case "list":
				var page struct{ Items []readback }
				call(t, map[string]any{"action": action, "task_id": design.TaskID, "all_projects": true}, &page)
				if len(page.Items) != 1 || page.Items[0].ID != design.ID {
					t.Fatal("expected the edited design in the list")
				}
				got = page.Items[0]
			default:
				call(t, map[string]any{"action": action, "task_id": design.TaskID}, &got)
			}
			check(t, got)
		})
	}
}

func TestDesignAttestMCP_FindingsAndErrors(t *testing.T) {
	for _, arm := range []string{"both", "object", "string", "unknown", "line_fraction", "line_null", "message_null", "negative_empty", "source_state", "stale", "foreign_field", "missing", "kind", "missing_task"} {
		t.Run(arm, func(t *testing.T) {
			p, c, design := handlerAttestationFixture(t, false)
			rule := "findings_invalid"
			code := "INVALID_PARAMS"
			switch arm {
			case "both":
				c["findings"] = []any{map[string]any{"message": "revise"}}
				c["findings_file"] = "x.json"
				rule = "findings_mutually_exclusive"
			case "object":
				c["findings"] = map[string]any{}
			case "string":
				c["findings"] = "[]"
			case "unknown":
				c["findings"] = []any{map[string]any{"message": "x", "unknown": true}}
			case "line_fraction":
				c["findings"] = []any{map[string]any{"message": "x", "line": 0.5}}
			case "line_null":
				c["findings"] = []any{map[string]any{"message": "x", "line": nil}}
			case "message_null":
				c["findings"] = []any{map[string]any{"message": nil}}
			case "negative_empty":
				c["verdict"] = "NEEDS_REVISION"
				rule = "findings_required"
			case "source_state":
				if _, err := p.services.entity.Tasks.TransitionTask(context.Background(), design.TaskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, ClaimedBy: "author", Force: true}); err != nil {
					t.Fatal(err)
				}
				rule = "attestation_source_state"
			case "stale":
				content := design.Content
				if _, err := p.store.UpdateDesign(context.Background(), design.ID, model.UpdateDesign{Content: &content}); err != nil {
					t.Fatal(err)
				}
				code = "CONFLICT"
				rule = "design_revision_mismatch"
			case "foreign_field":
				c["force"] = true
				rule = ""
			case "missing":
				delete(c, "structural_review_id")
				rule = ""
			case "kind":
				c["reviewer_kind"] = "Human"
				rule = "reviewer_kind_invalid"
			case "missing_task":
				c["task_id"] = "missing"
				code = "NOT_FOUND"
				rule = ""
			}
			_, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
			assertAttestProtocol(t, err, code, rule)
		})
	}
}

func TestDesignAttestMCP_RevisionAndVerdictReadback(t *testing.T) {
	for _, verdict := range []string{"APPROVED", "NEEDS_REVISION"} {
		t.Run(verdict, func(t *testing.T) {
			p, command, design := handlerAttestationFixture(t, true)
			command["verdict"] = verdict
			if verdict == "NEEDS_REVISION" {
				command["findings"] = []any{map[string]any{"message": "Explain the transaction boundary", "severity": "MEDIUM"}}
			}
			if _, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, command)); err != nil {
				t.Fatal(err)
			}
			read := func(action string) map[string]any {
				t.Helper()
				raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": action, "task_id": design.TaskID}))
				if err != nil {
					t.Fatal(err)
				}
				var result map[string]any
				if err := json.Unmarshal(raw, &result); err != nil {
					t.Fatal(err)
				}
				return result
			}
			for _, action := range []string{"status", "get_by_task"} {
				got := read(action)
				attestation := got["attestation"].(map[string]any)
				if got["approval_source"] != "design_review_attestation" || got["approval_valid"] != (verdict == "APPROVED") || attestation["verdict"] != verdict || attestation["structural_review_id"] != command["structural_review_id"] {
					t.Fatalf("verdict lost on %s: %+v", action, got)
				}
				if got["structural_review"] == nil {
					t.Fatalf("reviewed revision lost on %s: %+v", action, got)
				}
			}
			if verdict == "APPROVED" {
				command["verdict"] = "NEEDS_REVISION"
				command["findings"] = []any{map[string]any{"message": "Conflicting judgment", "severity": "MEDIUM"}}
				_, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, command))
				assertAttestProtocol(t, err, "CONFLICT", "approved_revision_immutable")
			}
			// Even identical bytes replaced through the ordinary writer are a new
			// revision; public evidence must retain the old record without granting it.
			content := design.Content
			if _, err := p.store.UpdateDesign(context.Background(), design.ID, model.UpdateDesign{Content: &content}); err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"status", "get_by_task"} {
				got := read(action)
				if got["approval_valid"] != false || got["attestation"] == nil || got["structural_review"] != nil {
					t.Fatalf("old revision accepted by %s: %+v", action, got)
				}
			}
		})
	}
}

func TestDesignAttestMCP_ManualAndOverrideReadback(t *testing.T) {
	for _, arm := range []struct{ name, evidence, source, rule string }{
		{"manual", `{}`, "legacy_or_manual", "approved_design_required"},
		{"override", `{"kind":"design_operator_override"}`, "operator_override", "operator_override_requires_audit_validation"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			p, _, design := handlerAttestationFixture(t, false)
			// A deliberately untrusted approval-shaped row characterizes refusal,
			// rather than serving as a normal permission fixture.
			status := "approved"
			if err := p.store.WithTx(context.Background(), func(tx storage.Store) error {
				_, err := tx.(storage.HistoricalDesignWriter).RestoreHistoricalDesign(context.Background(), design.ID, model.UpdateDesign{Status: &status})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := p.store.CreateReviewResult(context.Background(), model.CreateReviewResult{TaskID: design.TaskID, ReviewType: "design", Verdict: "approved", FindingsJSON: "[]", EvidenceJSON: arm.evidence}); err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"status", "get_by_task"} {
				raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": action, "task_id": design.TaskID}))
				if err != nil {
					t.Fatal(err)
				}
				var result map[string]any
				if err := json.Unmarshal(raw, &result); err != nil {
					t.Fatal(err)
				}
				if result["approval_valid"] != false || result["approval_source"] != arm.source || result["approval_rule"] != arm.rule || result["attestation"] != nil || result["legacy_grandfather"] != nil {
					t.Fatalf("unsupported approval granted on %s: %s", action, raw)
				}
			}
		})
	}
}

func TestDesignAttestMCP_UpgradeGrandfatherReadback(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(root, "sdlc.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ddl, err := os.ReadFile("internal/storage/sqlite/testdata/schema_v57.sql")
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
	// Preserve historical timestamp spelling in original rows while checking
	// that new migration snapshots use the canonical encoding of that instant.
	const oldTime = "2026-01-01T00:00:00Z"
	const taskTime = "2026-01-01T00:00:00.000000000Z"
	exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','cutover readback',?,?)`, oldTime, oldTime)
	for _, state := range []string{"ready_for_implementation", "design_ready", "in_progress"} {
		designTime := taskTime
		if state == "in_progress" {
			designTime = oldTime
		}
		exec(`INSERT INTO tasks(id,project_id,title,status,claimed_by,created_at,updated_at) VALUES(?,'project',?,?,'author',?,?)`, state, state, state, taskTime, taskTime)
		exec(`INSERT INTO designs(id,task_id,content,author,status,reviewed_at,created_at,updated_at) VALUES(?,?,'old stored artifact','author','approved',?,?,?)`, "design-"+state, state, designTime, designTime, designTime)
		exec(`INSERT INTO review_results(id,task_id,review_type,verdict,findings_json,reviewed_at,created_at,evidence_json) VALUES(?,?,'design','approved','[]',?,?,'')`, "review-"+state, state, oldTime, oldTime)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := New(path, WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	read := func(task, action string) map[string]any {
		t.Helper()
		raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, map[string]any{"action": action, "task_id": task}))
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, action := range []string{"status", "get_by_task"} {
		ready := read("ready_for_implementation", action)
		if ready["approval_source"] != "legacy_grandfathered" || ready["approval_valid"] != true || ready["attestation"] != nil || ready["structural_review"] != nil {
			t.Fatalf("frozen approval lost on %s: %+v", action, ready)
		}
		grant := ready["legacy_grandfather"].(map[string]any)
		revision := grant["approval_revision"].(map[string]any)
		if revision["design_updated_at"] != "2026-01-01T00:00:00.000000000Z" || grant["legacy_review_id"] != "review-ready_for_implementation" {
			t.Fatalf("historical snapshot changed: %+v", grant)
		}
		variable := read("in_progress", action)
		if variable["approval_valid"] != true || variable["approval_source"] != "legacy_grandfathered" {
			t.Fatalf("historical timestamp spelling lost permission: %+v", variable)
		}
		variableRevision := variable["legacy_grandfather"].(map[string]any)["approval_revision"].(map[string]any)
		if variableRevision["design_updated_at"] != taskTime {
			t.Fatalf("noncanonical migration snapshot: %+v", variableRevision)
		}
		draft := read("design_ready", action)
		if draft["approval_valid"] != false || draft["approval_source"] != "legacy_or_manual" || draft["legacy_grandfather"] != nil || draft["approval_rule"] != "approved_design_required" {
			t.Fatalf("not-yet-ready approval enrolled on %s: %+v", action, draft)
		}
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var originalTime string
	if err := db.QueryRow(`SELECT updated_at FROM designs WHERE id='design-in_progress'`).Scan(&originalTime); err != nil || originalTime != oldTime {
		t.Fatalf("migration rewrote historical timestamp: %q / %v", originalTime, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// A post-cutover promotion cannot enroll a new legacy pass.
	if _, err := p.services.entity.Tasks.TransitionTask(context.Background(), "design_ready", service.TaskTransitionCommand{Status: model.TaskStatusReadyForImplementation, Force: true}); err != nil {
		t.Fatal(err)
	}
	if got := read("design_ready", "status"); got["approval_valid"] != false || got["legacy_grandfather"] != nil {
		t.Fatalf("read-time enrollment accepted: %+v", got)
	}
	content := "old stored artifact"
	if _, err := p.store.UpdateDesign(context.Background(), "design-ready_for_implementation", model.UpdateDesign{Content: &content}); err != nil {
		t.Fatal(err)
	}
	if got := read("ready_for_implementation", "status"); got["approval_valid"] != false || got["approval_source"] != "legacy_grandfathered" || got["approval_rule"] != "design_revision_mismatch" {
		t.Fatalf("replacement retained frozen permission: %+v", got)
	}
}

func TestDesignAttestMCP_FindingsFile(t *testing.T) {
	for _, arm := range []string{"relative", "absolute", "outside", "symlink_outside", "directory", "missing", "oversize", "trailing", "content_null", "null", "blank", "wrong_type"} {
		t.Run(arm, func(t *testing.T) {
			p, c, _ := handlerAttestationFixture(t, false)
			path := filepath.Join(p.projectRoot, "findings.json")
			if err := os.WriteFile(path, []byte(`[{"message":" refine explanation ","severity":"low"}]`), 0600); err != nil {
				t.Fatal(err)
			}
			name := "findings.json"
			rule := ""
			switch arm {
			case "absolute":
				name = path
			case "outside", "symlink_outside":
				outside := filepath.Join(t.TempDir(), "findings.json")
				if err := os.WriteFile(outside, []byte(`[]`), 0600); err != nil {
					t.Fatal(err)
				}
				name = outside
				rule = "findings_file_outside_root"
				if arm == "symlink_outside" {
					link := filepath.Join(p.projectRoot, "link.json")
					if err := os.Symlink(outside, link); err != nil {
						t.Fatal(err)
					}
					name = link
				}
			case "directory":
				name = p.projectRoot
				rule = "findings_file_regular_required"
			case "missing":
				name = "missing.json"
				rule = "findings_file_unreadable"
			case "oversize":
				if err := os.WriteFile(path, make([]byte, 256*1024+1), 0600); err != nil {
					t.Fatal(err)
				}
				rule = "findings_file_too_large"
			case "content_null":
				if err := os.WriteFile(path, []byte(`null`), 0600); err != nil {
					t.Fatal(err)
				}
				rule = "findings_invalid"
			case "trailing":
				if err := os.WriteFile(path, []byte(`[] []`), 0600); err != nil {
					t.Fatal(err)
				}
				rule = "single_value"
			case "null":
				// A JSON null findings_file is absent, like an omitted field. This
				// NEEDS_REVISION arm has no inline findings, so an absent file and
				// absent findings refuse together for missing findings.
				rule = "findings_required"
			case "blank", "wrong_type":
				rule = "findings_file_invalid"
			}
			c["findings_file"] = name
			if arm == "null" {
				c["findings_file"] = nil
			}
			if arm == "blank" {
				c["findings_file"] = " "
			}
			if arm == "wrong_type" {
				c["findings_file"] = 3
			}
			c["verdict"] = "NEEDS_REVISION"
			raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
			if rule != "" {
				assertAttestProtocol(t, err, "INVALID_PARAMS", rule)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got service.DesignAttestationResult
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Task.Status != model.TaskStatusNeedsDesign || got.Design.Status != "draft" || got.Attestation.Findings[0].Message != "refine explanation" || got.Attestation.Findings[0].Severity != "LOW" {
				t.Fatalf("file feedback lost: %s", raw)
			}
		})
	}
}

func TestDesignAttestMCP_FindingsFileNullIsAbsent(t *testing.T) {
	t.Run("inline_findings", func(t *testing.T) {
		p, c, _ := handlerAttestationFixture(t, false)
		c["findings_file"] = nil
		c["findings"] = []any{map[string]any{"message": "keep this inline finding", "severity": "LOW"}}
		raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
		if err != nil {
			t.Fatalf("null findings_file with inline findings refused: %v", err)
		}
		var out service.DesignAttestationResult
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out.Attestation.Findings == nil || len(out.Attestation.Findings) != 1 || out.Attestation.Findings[0].Message != "keep this inline finding" {
			t.Fatalf("inline findings lost: %s", raw)
		}
	})
	t.Run("approved_without_findings", func(t *testing.T) {
		p, c, _ := handlerAttestationFixture(t, false)
		c["findings_file"] = nil
		raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
		if err != nil {
			t.Fatalf("null findings_file on APPROVED refused: %v", err)
		}
		var out service.DesignAttestationResult
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out.Task.Status != model.TaskStatusReadyForImplementation || out.Design.Status != "approved" || out.Attestation.Findings == nil || len(out.Attestation.Findings) != 0 {
			t.Fatalf("APPROVED without findings not granted: %s", raw)
		}
	})
	for _, arm := range []struct {
		name  string
		value any
	}{
		{"number", 3},
		{"object", map[string]any{"path": "findings.json"}},
	} {
		t.Run("wrong_type_"+arm.name, func(t *testing.T) {
			p, c, _ := handlerAttestationFixture(t, false)
			c["findings_file"] = arm.value
			_, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
			assertAttestProtocol(t, err, "INVALID_PARAMS", "findings_file_invalid")
		})
	}
}

func TestDesignAttestMCP_AbsentFindings(t *testing.T) {
	for _, verdict := range []string{"APPROVED", "NEEDS_REVISION"} {
		for _, shape := range []string{"absent", "null", "empty"} {
			for _, file := range []bool{false, true} {
				t.Run(verdict+"/"+shape+map[bool]string{false: "", true: "/file"}[file], func(t *testing.T) {
					p, c, _ := handlerAttestationFixture(t, false)
					c["verdict"] = verdict
					if shape == "null" {
						c["findings"] = nil
					}
					if shape == "empty" {
						c["findings"] = []any{}
					}
					if file {
						if err := os.WriteFile(filepath.Join(p.projectRoot, "findings.json"), []byte(`[{"message":"Review finding","severity":"LOW"}]`), 0600); err != nil {
							t.Fatal(err)
						}
						c["findings_file"] = "findings.json"
					}
					raw, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
					if verdict == "NEEDS_REVISION" && !file {
						assertAttestProtocol(t, err, "INVALID_PARAMS", "findings_required")
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					var out service.DesignAttestationResult
					if err := json.Unmarshal(raw, &out); err != nil {
						t.Fatal(err)
					}
					expected := 0
					if file {
						expected = 1
					}
					if out.Attestation.Findings == nil || len(out.Attestation.Findings) != expected {
						t.Fatalf("findings normalization: %s", raw)
					}
				})
			}
		}
	}
}

func TestDesignAttestMCP_EmptyFileRefusesWithoutWriting(t *testing.T) {
	for _, verdict := range []string{"APPROVED", "NEEDS_REVISION"} {
		for _, content := range []string{"", " \t\n"} {
			t.Run(verdict+"/"+map[bool]string{true: "empty", false: "whitespace"}[content == ""], func(t *testing.T) {
				p, c, d := handlerAttestationFixture(t, false)
				if err := os.WriteFile(filepath.Join(p.projectRoot, "findings.json"), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				c["findings_file"] = "findings.json"
				c["verdict"] = verdict
				_, err := p.HandleRequest(context.Background(), "designs", mustMarshal(t, c))
				defer func() { assertAttestProtocol(t, err, "INVALID_PARAMS", "syntax") }()
				rows, readErr := p.store.(storage.DesignAttestationReader).ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{DesignID: d.ID})
				if readErr != nil || len(rows) != 0 {
					t.Errorf("invalid file wrote evidence: %+v / %v", rows, readErr)
				}
			})
		}
	}
}
