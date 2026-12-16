package embeddedstorage

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain/reviewtest"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestReleaseShipped_ReportsOperatorOverride(t *testing.T) {
	_, store, _, release, review, pm := externalReviewFixture(t)
	router := plugin.NewComponentRouter(pm)
	ctx := context.Background()
	tasks, err := store.ListTasks(ctx, storage.TaskFilter{ReleaseID: release})
	if err != nil || len(tasks) == 0 {
		t.Fatalf("completed tasks fixture: %v (%v)", tasks, err)
	}
	db := store.(interface{ DB() *sql.DB }).DB()
	updated, err := db.Exec(`UPDATE task_status_log SET action_audit=json_set(action_audit,'$.design_approval',json(?))
		WHERE task_id=? AND lifecycle_seq IS NOT NULL AND to_status='completed'`,
		`{"approval_source":"operator_override","receipt_id":"override-fixture","design_id":"design-fixture","content_sha":"`+strings.Repeat("a", 64)+`","design_updated_at":"2026-01-01T00:00:00.000000000Z"}`, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		t.Fatalf("completion audit fixture updated %d rows: %v", count, err)
	}
	evidence, err := buildReleaseDeployEvidence(ctx, store, release, service.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := runReleaseShippedGate(ctx, evidence)
	if err != nil {
		t.Fatal(err)
	}
	var override, codeRefusal bool
	for _, v := range result.Violations {
		override = override || (v.Type == "design_operator_override" && strings.Contains(v.Description, "override-fixture"))
		codeRefusal = codeRefusal || strings.Contains(v.Description, "no release-scoped")
	}
	if !override || !codeRefusal || result.Passed {
		t.Fatalf("expected override advisory and separate code-review refusal: %+v", result.Violations)
	}

	marker, err := providerStorageCall(t, router, "begin_release_code_review", review)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := providerStorageCall(t, router, "complete_release_code_review", completeFromMarker(t, marker, review)); err != nil {
		t.Fatal(err)
	}
	reviewtest.Record(t, store, review, "example", "", nil)
	evidence, err = buildReleaseDeployEvidence(fixtureReviewContext(t, review.ID), store, release, service.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatal(err)
	}
	result, err = runReleaseShippedGate(ctx, evidence)
	if err != nil || !result.Passed {
		t.Fatalf("independent code review plus override must pass release gate: %+v (%v)", result, err)
	}

	if _, err := db.Exec(`UPDATE task_status_log SET action_audit=json_remove(action_audit,
		'$.design_approval','$.design_approval_checked') WHERE task_id=? AND to_status='completed'`, tasks[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateStatusTransition(ctx, model.CreateStatusTransition{
		TaskID: tasks[0].ID, FromStatus: "todo", ToStatus: "needs_design", ChangedBy: "fixture",
	}); err != nil {
		t.Fatal(err)
	}
	evidence, err = buildReleaseDeployEvidence(fixtureReviewContext(t, review.ID), store, release, service.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatal(err)
	}
	result, err = runReleaseShippedGate(ctx, evidence)
	if err != nil || !result.Passed || !slices.ContainsFunc(result.Violations, func(v gate.Violation) bool {
		return v.Type == "design_approval_unverified"
	}) {
		t.Fatalf("historical completion must retain a nonblocking unverified label: %+v (%v)", result, err)
	}
}
