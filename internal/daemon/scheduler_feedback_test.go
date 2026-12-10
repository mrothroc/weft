package daemon

import (
	"encoding/json"
	"testing"

	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestSchedulerPayloadFeedback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	payload := HydratedWorkPayload{Schema: HydratedWorkPayloadSchema, Quest: &iexecutor.Quest{Task: iexecutor.TaskIdentity{ID: "fixture"}}}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{"work_item_payload": raw, "revision": json.RawMessage(`{"attempt":1,"findings":[{"severity":"MEDIUM","message":"repair boundary"}]}`), "resume_decisions": json.RawMessage(`[{"question":"Which boundary?","answer":"Existing port"}]`)}
	quest, err := NewQuestPayloadHydrator().Hydrate(t.Context(), fields)
	if err != nil {
		t.Fatal(err)
	}
	if quest.Revision == nil || quest.Revision.Findings[0].Message != "repair boundary" || len(quest.ResumeDecisions) != 1 || quest.ResumeDecisions[0].Answer != "Existing port" {
		t.Fatalf("scheduler dropped feedback: %+v", quest)
	}
	fields["resume_decisions"] = false
	if _, err := NewQuestPayloadHydrator().Hydrate(t.Context(), fields); err == nil {
		t.Fatal("malformed scheduler resume decisions accepted")
	}
}
