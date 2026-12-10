package schemas

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTaskActionsRequireTaskID(t *testing.T) {
	raw, err := Read("tasks")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"get", "delete", "update"} {
		branch := findActionBranch(t, schema, action)
		required, _ := branch["required"].([]any)
		if !slices.Contains(required, "task_id") {
			t.Errorf("%s required = %v, want task_id", action, required)
		}
	}
}
