package pluginproxy

import (
	"reflect"
	"testing"
)

func TestReleasesUpdate_RoutesCodeReviewDeferralsFlat(t *testing.T) {
	got := runReleasesUpdate(t, "--release-id", "release", "--status", "deployed", "--operator", "operator",
		"--code-review-deferrals", `[{"finding":"finding","task_id":"backlog","named_test":"TestDeferredBehavior","reason":"tracked"}]`)
	want := []any{map[string]any{"finding": "finding", "task_id": "backlog", "named_test": "TestDeferredBehavior", "reason": "tracked"}}
	if !reflect.DeepEqual(got["code_review_deferrals"], want) || got["operator"] != "operator" || got["update_fields"] != nil {
		t.Fatalf("invalid deferral arguments: %#v", got)
	}
}
