package service_test

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

func testDesignContent(prefix string) string {
	sections := map[string]string{}
	for _, name := range shareddesigns.RequiredSections() {
		text := prefix + " detailed reasoning and objective verification for " + name + ". Security boundaries and tests are explicit."
		switch name {
		case "proposed_solution":
			text += "<alternatives_considered>Reject stale drafts rather than merging authors.</alternatives_considered>"
		case "implementation_plan":
			text += "<phases>Implement explicit discard and verify fresh publication.</phases>"
		}
		sections[name] = text
	}
	return shareddesigns.AssembleSections(sections, shareddesigns.NoopStripper{})
}

func testDesignPublication(actor, revision string) *executor.ArtifactRequest {
	r := executor.ArtifactRequest{Phase: "publish", ExpectedRevision: revision}
	for _, name := range shareddesigns.RequiredSections() {
		text := actor + " detailed reasoning and objective verification for " + name + ". Security boundaries and tests are explicit."
		switch name {
		case "proposed_solution":
			text += "<alternatives_considered>Reject stale drafts rather than merging authors.</alternatives_considered>"
		case "implementation_plan":
			text += "<phases>Implement explicit discard and verify fresh publication.</phases>"
		}
		r.Files = append(r.Files, executor.ArtifactFile{Name: name, Path: ".weft/artifacts/" + name + ".md", Content: []byte(text)})
	}
	return &r
}

func requireForeignKeysClean(t *testing.T, store *sqlite.SQLiteStore) {
	t.Helper()
	rows, err := store.DB().Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var table string
		var rowid any
		var parent, fkid string
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("foreign_key_check violation: table=%s rowid=%v parent=%s fkid=%s", table, rowid, parent, fkid)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestAdhocDesignAfterExplicitDeleteOfSessionDraft(t *testing.T) {
	i := conformancetest.NewAdhocIssuer(t)
	f, c := nativeAdhocFixture(t, i)
	store := c.Store.(*sqlite.SQLiteStore)
	ctx := t.Context()
	sqlitetest.ForceTaskStatus(t, store, f.Scope.TaskRef, "needs_design", "")

	old, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: f.Scope.TaskRef, Content: testDesignContent("session"), Author: "session-author"})
	if err != nil {
		t.Fatal(err)
	}
	oldStructural, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, old, &pluginreview.StructuralDesignReviewResult{
		ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true,
		Disposition:  pluginreview.StructuralPreconditionPassed,
		ChecksRun:    []string{pluginreview.KBConstraintCheckName},
		CheckResults: []pluginreview.StructuralCheck{{Name: pluginreview.KBConstraintCheckName, Completed: true}},
		Findings:     []pluginreview.Finding{},
	})
	if err != nil {
		t.Fatal(err)
	}
	tasks := service.NewTaskService(service.DepsFromFullStore(store))
	attestations := service.NewDesignAttestationService(store, tasks)
	if _, err = attestations.Attest(ctx, service.DesignAttestationCommand{
		TaskID: f.Scope.TaskRef, StructuralReviewID: oldStructural.ID,
		ReviewerID: "session-reviewer", ReviewerKind: "human", Verdict: model.DesignAttestationNeedsRevision,
		Findings: []pluginreview.Finding{{Message: "revise the session draft", Severity: "MEDIUM"}},
	}); err != nil {
		t.Fatal(err)
	}

	d := draftRun{issuer: i, coord: c, scope: f.Scope, actor: "adhoc-agent"}
	d.start(t)
	result, err := c.Apply(ctx, d.request(t, "artifact", &executor.ArtifactRequest{Phase: "prepare"}))
	if err != nil {
		t.Fatal(err)
	}
	if result.Receipt.Phase != "refused" || result.Receipt.ArtifactReason != "ARTIFACT_REVISION_CONFLICT" {
		t.Fatalf("prepare receipt = %+v", result.Receipt)
	}
	for _, want := range []string{"inspect the original publication, failure and release", "designs delete", "can remove linked attestations"} {
		if !strings.Contains(result.Receipt.Refusal, want) {
			t.Fatalf("prepare refusal %q missing %q", result.Receipt.Refusal, want)
		}
	}
	unchanged, err := store.GetDesign(ctx, old.ID)
	if err != nil || unchanged.Content != old.Content || unchanged.Author != old.Author {
		t.Fatalf("refused prepare changed draft: %+v %v", unchanged, err)
	}

	d.apply(t, "fail", nil)
	d.apply(t, "release", nil)
	if err = service.NewDesignService(store).Delete(ctx, old.ID); err != nil {
		t.Fatalf("explicit designs delete: %v", err)
	}
	if _, err = store.GetDesign(ctx, old.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("deleted draft still readable: %v", err)
	}

	d.actor = "fresh-agent"
	d.failReason = ""
	d.start(t)
	prepared := d.apply(t, "artifact", &executor.ArtifactRequest{Phase: "prepare"})
	a := d.apply(t, "artifact", testDesignPublication(d.actor, prepared.Revision))
	task, err := store.GetTask(ctx, f.Scope.TaskRef)
	if err != nil {
		t.Fatal(err)
	}
	current, err := store.GetDesignByTaskID(ctx, f.Scope.TaskRef)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusDesignReady || current.ID == old.ID || current.Author != d.actor || a.StoredRef != current.ID || a.Receipt == "" || a.Receipt == oldStructural.ID {
		t.Fatalf("fresh design run: task=%+v design=%+v ack=%+v", task, current, a)
	}
	d.apply(t, "release", nil)

	approval, err := attestations.Attest(ctx, service.DesignAttestationCommand{
		TaskID: f.Scope.TaskRef, StructuralReviewID: a.Receipt,
		ReviewerID: "independent-reviewer", ReviewerKind: "human", Verdict: model.DesignAttestationApproved,
	})
	if err != nil {
		t.Fatalf("approval blocked by deleted draft reviews: %v", err)
	}
	if approval.Design.ID != current.ID || approval.Design.Status != string(model.DesignStatusApproved) || approval.Task.Status != model.TaskStatusReadyForImplementation {
		t.Fatalf("approval result = %+v", approval)
	}
}

func TestDesignDeleteRefusedWhileActiveAcquisitionReferencesDraft(t *testing.T) {
	for _, mode := range []string{"replacement_binding", "task_guard"} {
		t.Run(mode, func(t *testing.T) {
			i := conformancetest.NewAdhocIssuer(t)
			f, c := nativeAdhocFixture(t, i)
			store := c.Store.(*sqlite.SQLiteStore)
			ctx := t.Context()
			sqlitetest.ForceTaskStatus(t, store, f.Scope.TaskRef, "needs_design", "")
			author := "session-author"
			if mode == "task_guard" {
				author = "adhoc-agent"
			}
			draft, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: f.Scope.TaskRef, Content: testDesignContent("draft"), Author: author})
			if err != nil {
				t.Fatal(err)
			}
			d := draftRun{issuer: i, coord: c, scope: f.Scope, actor: "adhoc-agent"}
			d.start(t)
			binding := d.request(t, "release", nil).Operation.BindingID
			var replacement string
			if err = store.DB().QueryRow(`SELECT COALESCE(replacement_binding,'') FROM designs WHERE id=?`, draft.ID).Scan(&replacement); err != nil {
				t.Fatal(err)
			}
			if mode == "replacement_binding" && replacement != binding {
				t.Fatalf("replacement binding = %q, want %q", replacement, binding)
			}
			if mode == "task_guard" && replacement != "" {
				t.Fatalf("task guard fixture unexpectedly bound replacement %q", replacement)
			}
			before, err := store.GetDesign(ctx, draft.ID)
			if err != nil {
				t.Fatal(err)
			}
			beforeGuard := 0
			if err = store.DB().QueryRow(`SELECT count(*) FROM adhoc_task_guards WHERE binding_id=?`, binding).Scan(&beforeGuard); err != nil || beforeGuard != 1 {
				t.Fatal(beforeGuard, err)
			}

			err = service.NewDesignService(store).Delete(ctx, draft.ID)
			var refusal *storage.DesignDeleteRefusedError
			if !errors.As(err, &refusal) || !errors.Is(err, model.ErrConflict) || !strings.Contains(err.Error(), binding) || !strings.Contains(err.Error(), "release") {
				t.Fatalf("delete refusal = %v", err)
			}
			if mode == "task_guard" && !strings.Contains(err.Error(), "task guard") || mode == "replacement_binding" && !strings.Contains(err.Error(), "replacement binding") {
				t.Fatalf("refusal did not name %s: %v", mode, err)
			}
			after, err := store.GetDesign(ctx, draft.ID)
			if err != nil || after.Content != before.Content || after.Author != before.Author || after.UpdatedAt != before.UpdatedAt {
				t.Fatalf("refused delete changed draft: before=%+v after=%+v err=%v", before, after, err)
			}
			var afterGuard int
			if err = store.DB().QueryRow(`SELECT count(*) FROM adhoc_task_guards WHERE binding_id=?`, binding).Scan(&afterGuard); err != nil || afterGuard != 1 {
				t.Fatalf("refused delete changed guard: count=%d err=%v", afterGuard, err)
			}
			requireForeignKeysClean(t, store)

			d.apply(t, "release", nil)
			if err = service.NewDesignService(store).Delete(ctx, draft.ID); err != nil {
				t.Fatalf("delete after release: %v", err)
			}
			if _, err = store.GetDesign(ctx, draft.ID); !errors.Is(err, model.ErrNotFound) {
				t.Fatalf("deleted draft still readable: %v", err)
			}
			var guards int
			if err = store.DB().QueryRow(`SELECT count(*) FROM adhoc_task_guards WHERE task_id=?`, f.Scope.TaskRef).Scan(&guards); err != nil || guards != 0 {
				t.Fatalf("guard not released: count=%d err=%v", guards, err)
			}
			requireForeignKeysClean(t, store)
		})
	}
}

func TestPrepareRefusalNamesDesignsDeleteRemedy(t *testing.T) {
	i := conformancetest.NewAdhocIssuer(t)
	f, c := nativeAdhocFixture(t, i)
	store := c.Store.(*sqlite.SQLiteStore)
	ctx := t.Context()
	sqlitetest.ForceTaskStatus(t, store, f.Scope.TaskRef, "needs_design", "")
	if _, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: f.Scope.TaskRef, Content: testDesignContent("session"), Author: "session-author"}); err != nil {
		t.Fatal(err)
	}
	d := draftRun{issuer: i, coord: c, scope: f.Scope, actor: "adhoc-agent"}
	d.start(t)
	result, err := c.Apply(ctx, d.request(t, "artifact", &executor.ArtifactRequest{Phase: "prepare"}))
	if err != nil || result.Receipt.Phase != "refused" || result.Receipt.ArtifactReason != "ARTIFACT_REVISION_CONFLICT" {
		t.Fatalf("prepare result=%+v err=%v", result.Receipt, err)
	}
	for _, want := range []string{"inspect the original publication, failure and release", "designs delete", "can remove linked attestations"} {
		if !strings.Contains(result.Receipt.Refusal, want) {
			t.Fatalf("refusal %q missing %q", result.Receipt.Refusal, want)
		}
	}
}
