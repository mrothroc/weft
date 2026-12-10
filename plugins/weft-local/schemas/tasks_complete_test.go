package schemas_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskCompletionSchemaContract(t *testing.T) {
	for _, name := range []string{"full/tasks.json", "tasks.json"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(schemasDir(t), name))
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			contains := func(values any, want string) bool {
				xs, _ := values.([]any)
				for _, x := range xs {
					if x == want {
						return true
					}
				}
				return false
			}
			if contains(doc["required"], "summary") {
				t.Fatal("summary must not be required for other actions at root")
			}
			found := 0
			for _, item := range doc["oneOf"].([]any) {
				branch := item.(map[string]any)
				props := branch["properties"].(map[string]any)
				action := props["action"].(map[string]any)["const"]
				if action != "complete" {
					if contains(branch["required"], "summary") {
						t.Errorf("%s requires completion summary", action)
					}
					continue
				}
				found++
				for _, field := range []string{"action", "task_id", "agent_id", "summary"} {
					if !contains(branch["required"], field) {
						t.Errorf("complete missing required field: %s", field)
					}
				}
				summary := props["summary"].(map[string]any)
				if summary["type"] != "string" {
					t.Errorf("summary type = %v", summary["type"])
				}
				for label, description := range map[string]any{"root": doc["description"], "branch": branch["description"], "summary": summary["description"]} {
					prose, _ := description.(string)
					for _, word := range []string{"claimed", "in_progress", "claimed_by", "summary", "claim", "read back"} {
						if !strings.Contains(prose, word) {
							t.Errorf("%s description omits %q", label, word)
						}
					}
				}
				agent := props["agent_id"].(map[string]any)["description"].(string)
				if !strings.Contains(agent, "claimed_by") || !strings.Contains(agent, "must match") {
					t.Errorf("agent ownership omitted: %s", agent)
				}
			}
			if found != 1 {
				t.Errorf("complete branches = %d", found)
			}
		})
	}
}
