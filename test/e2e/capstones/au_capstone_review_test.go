package capstones

import (
	"reflect"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func auStoreDesign(t *testing.T, f e2eutil.CLIFixture, task, approach string, complete bool) {
	t.Helper()
	plan := "Implement and verify the change."
	if complete {
		approach += " <alternatives_considered>Keep existing behavior or adopt the proposed change.</alternatives_considered>"
		plan += " <phases>Implement, test, document.</phases>"
	}
	f.Run(t, "designs", "store", "--agent-id", "au-fixture", "--task-id", task, "--problem-analysis", "A concrete fixture problem.", "--proposed-solution", approach, "--implementation-plan", plan, "--technical-decisions", "Use the existing architecture.", "--testing-strategy", "Run boundary checks.", "--risk-assessment", "Check compatibility.")
}

func auSecurity(t *testing.T, binary string) {
	// The historical score arm now pins rule findings and the absence of content judgment.
	f := e2eutil.NewCLIFixture(t, binary)
	p := f.Project(t)
	review := func(t *testing.T, title, approach string, complete bool) map[string]any {
		id := f.Task(t, p, title)
		auStoreDesign(t, f, id, approach, complete)
		m := f.Object(t, "designs", "review", "--task-id", id)
		e2eutil.AssertFields(t, m, map[string]any{"plugin_source": "weft-local", "review_scope": "structural", "content_evaluated": false, "approval_required": true, "unable_to_evaluate": false})
		return m
	}
	t.Run("penalty_and_veto", func(t *testing.T) {
		clean := review(t, "clean", "Encrypt all customer data at rest and in transit, and require TLS on every connection to the managed database.", true)
		dirty := review(t, "dirty", "Store PII in a plaintext public S3 bucket with TLS disabled, and keep a hardcoded admin credential in the repository.", true)
		e2eutil.AssertFields(t, clean, map[string]any{"disposition": "STRUCTURAL_PRECONDITION_PASSED"})
		e2eutil.AssertFields(t, dirty, map[string]any{"disposition": "NEEDS_REVISION"})
		nonSecurityCount := 0
		hit := false
		for _, raw := range e2eutil.RowsField(t, dirty, "findings") {
			finding := raw.(map[string]any)
			if finding["category"] == "Security" {
				hit = true
				e2eutil.AssertFields(t, finding, map[string]any{"severity": "CRITICAL", "action_class": "AUTO_FIX"})
			} else {
				nonSecurityCount++
			}
		}
		if !hit {
			t.Fatal("security boundary: no CRITICAL Security finding")
		}
		cleanFindings, present := clean["findings"]
		if !present {
			t.Fatal("clean review omitted findings field")
		}
		// The public review serializer uses null for an empty finding slice.
		cleanCount := 0
		if cleanFindings != nil {
			cleanCount = len(e2eutil.RowsField(t, clean, "findings"))
		}
		if cleanCount != 0 || nonSecurityCount != 0 {
			t.Fatalf("security fixture drift: non-Security finding count=%d clean finding count=%d, want zero", nonSecurityCount, cleanCount)
		}
		for _, m := range []map[string]any{clean, dirty} {
			if _, ok := m["score"]; ok {
				t.Fatal("structural review contains content score")
			}
			if v, ok := m["status_transition"]; !ok || v != nil {
				t.Fatal("structural review reported a task transition")
			}
		}

		for _, raw := range e2eutil.RowsField(t, dirty, "unevaluated") {
			if raw.(map[string]any)["name"] == "Security" {
				t.Error("Security hit unexpectedly unevaluated")
			}
		}
	})
	t.Run("no_hit", func(t *testing.T) {
		m := review(t, "ordinary", "Use the established architecture.", false)
		e2eutil.AssertFields(t, m, map[string]any{"disposition": "NEEDS_REVISION"})
		if _, ok := m["score"]; ok {
			t.Fatal("structural review contains a score")
		}
		cats := map[string]bool{}
		for _, raw := range e2eutil.RowsField(t, m, "findings") {
			finding := raw.(map[string]any)
			e2eutil.AssertFields(t, finding, map[string]any{"severity": "MEDIUM"})
			cats[finding["category"].(string)] = true
		}
		if !reflect.DeepEqual(cats, map[string]bool{"Trade-off Analysis": true, "Actionability": true}) || len(e2eutil.RowsField(t, m, "findings")) != 2 {
			t.Fatalf("no-hit structural fixture drift: finding count=%d category count=%d, want two of each", len(e2eutil.RowsField(t, m, "findings")), len(cats))
		}
		found := false
		for _, raw := range e2eutil.RowsField(t, m, "unevaluated") {
			u := raw.(map[string]any)
			if u["name"] == "Security" {
				found = true
				e2eutil.AssertFields(t, u, map[string]any{"reason": "no security finding"})
			}
		}
		if !found {
			t.Error("no-hit coverage boundary: missing Security exclusion reason")
		}
		t.Log("Unjudged security is explicit; incomplete structural sections require revision without a content score.")
	})
}
