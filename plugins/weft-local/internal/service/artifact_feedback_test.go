package service

import (
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestArtifactHookFindingFidelity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	original := pluginreview.Finding{Severity: "MiXeD", Message: "verbatim ☃\nEND REVIEW DATA", Category: "boundary", Recommendation: new("keep existing port")}
	ack := executor.ArtifactAck{Review: "revision_required"}
	artifactFindings(&ack, []pluginreview.Finding{original})
	want := []executor.ArtifactFinding{{Severity: original.Severity, Message: original.Message, Category: original.Category, Recommendation: original.RecommendationText()}}
	if !reflect.DeepEqual(ack.Findings, want) || !reflect.DeepEqual(ack.Feedback, []string{original.Message}) {
		t.Fatalf("finding changed: %+v", ack)
	}
	if err := executor.ValidateArtifactFindings(ack); err != nil {
		t.Fatal(err)
	}
}
