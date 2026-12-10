package executor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFeedbackDecodeAtHydrationBoundary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	fields := map[string]any{"revision": json.RawMessage(`{"attempt":1,"gate_name":"inspect","instructions":"retry guidance","findings":[{"severity":"HIGH","message":"repair","recommendation":"keep existing port"}]}`), "resume_decisions": json.RawMessage(`[{"question":"Which port?","answer":"The existing one"}]`)}
	quest, err := NewMapHydrator().Hydrate(context.Background(), fields)
	if err != nil {
		t.Fatal(err)
	}
	if quest.Revision == nil || quest.Revision.Instructions != "retry guidance" || quest.Revision.Findings[0].Recommendation != "keep existing port" || len(quest.ResumeDecisions) != 1 || quest.ResumeDecisions[0].Answer != "The existing one" {
		t.Fatalf("feedback dropped: %+v", quest)
	}
	if _, ok := quest.Context.Extra["revision"]; ok {
		t.Fatal("feedback duplicated in untyped Extra")
	}
	before := quest.Revision
	if err := DecodeFeedbackContext(map[string]any{}, quest); err != nil || quest.Revision != before {
		t.Fatal("absent outer field replaced embedded feedback", err)
	}
	for _, key := range []string{"revision", "resume_decisions"} {
		if err := DecodeFeedbackContext(map[string]any{key: 42}, &Quest{}); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("malformed %s was discarded: %v", key, err)
		}
	}
}
