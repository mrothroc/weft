package weftplatform

import (
	"strings"
	"testing"
)

func TestCustomWorkflowStoredTaskGuidance(t *testing.T) {
	data, err := SkillsFS.ReadFile("skills/custom-workflow.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"weft-local", "stored task", "workflow_status_unmappable", "weft workflow show", "name: in_progress", "from: in_progress", "to: [completed, failed]"} {
		if !strings.Contains(string(data), text) {
			t.Errorf("missing %q", text)
		}
	}
}
