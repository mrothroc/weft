package schemas_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskDependencySchemaDescriptions(t *testing.T) {
	for _, name := range []string{"full/tasks.json", "tasks.json"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(schemasDir(t), name))
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				OneOf []struct {
					Description string `json:"description"`
					Properties  struct {
						Action struct {
							Const string `json:"const"`
						} `json:"action"`
					} `json:"properties"`
				} `json:"oneOf"`
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}

			descriptions := make(map[string]string)
			for _, branch := range doc.OneOf {
				descriptions[branch.Properties.Action.Const] = branch.Description
			}
			for _, action := range []string{"add_dep", "list_deps"} {
				for _, phrase := range []string{"not enforced at claim time", "frontier scheduling", "implementation entry"} {
					if !strings.Contains(descriptions[action], phrase) {
						t.Errorf("%s description omits %q", action, phrase)
					}
				}
			}
		})
	}
}
