package schemas

import (
	"encoding/json"
	"testing"
)

func TestWorkLogPaginationSchema(t *testing.T) {
	raw, err := Read("tasks")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OneOf []struct {
			Properties map[string]struct {
				Const   string `json:"const"`
				Type    string `json:"type"`
				Default *int   `json:"default"`
			} `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, action := range doc.OneOf {
		if action.Properties["action"].Const != "list_work_logs" {
			continue
		}
		for key, want := range map[string]int{"offset": 0, "limit": 50} {
			prop := action.Properties[key]
			if prop.Type != "integer" || prop.Default == nil || *prop.Default != want {
				t.Errorf("list_work_logs %s must advertise integer default %d, got %+v", key, want, prop)
			}
		}
		return
	}
	t.Fatal("missing list_work_logs action")
}
