package gates

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

func deferralGateFixture(t *testing.T, severity, category, taskID, criteria string, alterRef bool) ReleaseDeployInput {
	t.Helper()
	in := contractInput(contractFixture())
	raw, err := json.Marshal(map[string]string{"severity": severity, "category": category, "message": "Review the user path"})
	if err != nil {
		t.Fatal(err)
	}
	ref := "v1:review:1:" + releasecode.Hash(raw)
	if alterRef {
		ref = "v1:review:1:" + strings.Repeat("0", 64)
	}
	fields, err := json.Marshal(map[string]any{
		"LatestVerdict": "needs_revision", "LatestReviewID": "review", "LatestFindingsJSON": "[" + string(raw) + "]",
		"DeferralOperator": "operator",
		"Deferrals":        []map[string]string{{"finding": ref, "task_id": taskID, "named_test": "TestDeferredBehavior", "reason": "Follow-up is tracked"}},
		"DeferralTasks":    map[string]any{"task": map[string]any{"Task": map[string]string{"id": "task", "project_id": "project", "status": "todo", "acceptance_criteria": criteria}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fields, &in.CodeReview); err != nil {
		t.Fatal(err)
	}
	return in
}

func TestReleaseShipped_AcceptsNamedHighDeferral(t *testing.T) {
	in := deferralGateFixture(t, " High ", "Code Quality", "task", "Add `TestDeferredBehavior`.", false)
	if got, _ := runCodeReviewEvidenceCheck(in); hasBlockingViolation(got) || len(got) != 1 || got[0].Type != "code_review_deferral" {
		t.Fatalf("expected one deferral advisory and admission, got %+v", got)
	}
}

func TestReleaseShipped_RefusesInvalidDeferrals(t *testing.T) {
	for _, tc := range []struct{ name, severity, task, criteria, remedy string }{
		{"critical", " critical ", "task", "TestDeferredBehavior", "fix the finding"},
		{"missing_link", "HIGH", "", "TestDeferredBehavior", "link an open backlog task"},
		{"task_has_no_named_test", "HIGH", "task", "TestDeferredBehaviorExtra", "add the exact test name"},
		{"finding_absent_from_latest_review", "HIGH", "task", "TestDeferredBehavior", "copy the finding reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := deferralGateFixture(t, tc.severity, "Code Quality", tc.task, tc.criteria, tc.name == "finding_absent_from_latest_review")
			assertDeferralRefusal(t, in, tc.remedy)
		})
	}
}

func TestReleaseShipped_RefusesProtectedHighDeferrals(t *testing.T) {
	for _, tc := range []struct{ name, category string }{
		{"security", " Security "}, {"isolation", "ISOLATION"}, {"data_loss", "Data Loss"}, {"data_loss_hyphen", "data-loss"}, {"data_loss_underscore", "data_loss"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := deferralGateFixture(t, "HIGH", tc.category, "task", "TestDeferredBehavior", false)
			assertDeferralRefusal(t, in, "protected HIGH")
		})
	}
}

func TestReleaseShipped_DeferralsRequireLatestCompleteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, remedy string
		change       func(*CodeReviewEvidence)
	}{
		{"new_row", "copy the finding reference", func(e *CodeReviewEvidence) { applyDeferralEvidence(t, e, `{"LatestReviewID":"next"}`) }},
		{"incomplete", "escalate", func(e *CodeReviewEvidence) { e.LatestVerdict = "escalate" }},
		{"wrong_root", "commit/root mismatch", func(e *CodeReviewEvidence) { e.DeployRoot = t.TempDir() }},
		{"wrong_head", "commit/root mismatch", func(e *CodeReviewEvidence) { e.DeployCommit = strings.Repeat("c", 40) }},
		{"wrong_scope", "scope", func(e *CodeReviewEvidence) { e.ProjectID = "other" }},
		{"bad_evidence", "invalid release-scoped", func(e *CodeReviewEvidence) { e.LatestEvidenceJSON = "{" }},
		{"no_blockers", "no CRITICAL or HIGH", func(e *CodeReviewEvidence) { applyDeferralEvidence(t, e, `{"LatestFindingsJSON":"[]"}`) }},
		{"rejected", "rejected", func(e *CodeReviewEvidence) { e.LatestVerdict = "rejected" }},
		{"approved", "omit --code-review-deferrals", func(e *CodeReviewEvidence) { e.LatestVerdict = "approved" }},
		{"unknown_severity", "unknown severity", func(e *CodeReviewEvidence) {
			applyDeferralEvidence(t, e, `{"LatestFindingsJSON":"[{\"severity\":\"UNKNOWN\",\"category\":\"Code Quality\",\"message\":\"unclear\"}]"}`)
		}},
		{"unknown_category", "unknown HIGH category", func(e *CodeReviewEvidence) {
			applyDeferralEvidence(t, e, `{"LatestFindingsJSON":"[{\"severity\":\"HIGH\",\"category\":\"Unexpected\",\"message\":\"unclear\"}]"}`)
		}},
		{"duplicate", "duplicate deferral", func(e *CodeReviewEvidence) { e.Deferrals = append(e.Deferrals, e.Deferrals[0]) }},
		{"extra", "absent from the latest review", func(e *CodeReviewEvidence) {
			extra := e.Deferrals[0]
			extra.Finding = "v1:review:2:" + strings.Repeat("0", 64)
			e.Deferrals = append(e.Deferrals, extra)
		}},
		{"second_high", "supply a deferral", func(e *CodeReviewEvidence) {
			applyDeferralEvidence(t, e, `{"LatestFindingsJSON":"[{\"category\":\"Code Quality\",\"message\":\"Review the user path\",\"severity\":\"HIGH\"},{\"severity\":\"HIGH\",\"category\":\"Testing\",\"message\":\"second\"}]"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := deferralGateFixture(t, "HIGH", "Code Quality", "task", "TestDeferredBehavior", false)
			tc.change(&in.CodeReview)
			assertDeferralRefusal(t, in, tc.remedy)
		})
	}
}

func applyDeferralEvidence(t *testing.T, e *CodeReviewEvidence, raw string) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), e); err != nil {
		t.Fatal(err)
	}
}

func assertDeferralRefusal(t *testing.T, in ReleaseDeployInput, remedy string) {
	t.Helper()
	got, _ := runCodeReviewEvidenceCheck(in)
	if !hasBlockingViolation(got) {
		t.Fatalf("unsafe deferral admitted: %+v", got)
	}
	if !strings.Contains(fmt.Sprint(got), remedy) {
		t.Fatalf("expected remedy %q in %+v", remedy, got)
	}
}
