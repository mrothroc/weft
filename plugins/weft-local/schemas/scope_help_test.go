package schemas_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestReadProjectScopeHelp(t *testing.T) {
	for _, tool := range []string{"releases", "tasks", "epics", "journeys", "designs", "decisions", "knowledge"} {
		raw, err := os.ReadFile(filepath.Join(schemasDir(t), "full", tool+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			OneOf []struct {
				Properties map[string]struct {
					Const       string `json:"const"`
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"oneOf"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		for _, action := range schema.OneOf {
			name := action.Properties["action"].Const
			if name != "list" && name != "search" {
				continue
			}
			if got := action.Properties["project_id"].Description; got != "Explicit project scope (overrides workspace membership)" {
				t.Errorf("%s.%s project scope help=%q", tool, name, got)
			}
		}
	}
}
