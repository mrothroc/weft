package cliexec

import (
	"reflect"
	"strings"
	"testing"

	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestFeedbackRenderedOnceAndQuestUnchanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	q := &iexecutor.Quest{RenderedSections: []string{"provider context"}, Revision: &iexecutor.RevisionInfo{Attempt: 1, Findings: []iexecutor.GateFinding{{Severity: "custom", Message: "repair"}}}}
	once := AppendFeedbackData("original", q)
	if again := AppendFeedbackData(once, q); again != once || strings.Count(again, "BEGIN REVIEW DATA") != 1 {
		t.Fatal("feedback duplicated")
	}
	copy := QuestWithFeedbackData(q)
	if !reflect.DeepEqual(q.RenderedSections, []string{"provider context"}) || len(copy.RenderedSections) != 2 {
		t.Fatal("mutated quest section slice")
	}
	if got := QuestWithFeedbackData(copy); len(got.RenderedSections) != 2 {
		t.Fatal("wire feedback duplicated")
	}
	empty := &iexecutor.Quest{}
	if AppendFeedbackData("original\n", empty) != "original\n" || RenderFeedbackData(empty) != "" {
		t.Fatal("feedback-free bytes changed")
	}
}
