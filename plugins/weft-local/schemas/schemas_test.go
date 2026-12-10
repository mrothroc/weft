package schemas_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// schemasDir returns the absolute path to the schemas directory.
func schemasDir(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("unable to determine test file location")
	}
	return filepath.Dir(filename)
}

// expectedTools lists all tool schema files that must exist.
var expectedTools = []string{
	"code",
	"tasks",
	"projects",
	"export",
	"import",
	"releases",
	"epics",
	"journeys",
	"designs",
	"decisions",
	"knowledge",
}

var noActionTools = map[string]bool{
	"export": true,
	"import": true,
}

// jsonSchema represents the top-level structure of a JSON Schema document.
type jsonSchema struct {
	Schema      string        `json:"$schema"`
	ID          string        `json:"$id"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Type        string        `json:"type"`
	Required    []string      `json:"required"`
	Properties  properties    `json:"properties"`
	OneOf       []interface{} `json:"oneOf"`
}

type properties struct {
	Action actionProperty `json:"action"`
}

type actionProperty struct {
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Enum        []string `json:"enum"`
}

// oneOfEntry represents a single entry in the oneOf array.
type oneOfEntry struct {
	Properties map[string]interface{} `json:"properties"`
	Required   []string               `json:"required"`
}

func TestToolSchemasExist(t *testing.T) {
	dir := schemasDir(t)
	for _, tool := range expectedTools {
		path := filepath.Join(dir, tool+".json")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Errorf("missing schema file: %s.json", tool)
		}
	}
}

func TestToolSchemasValid(t *testing.T) {
	dir := schemasDir(t)

	for _, tool := range expectedTools {
		t.Run(tool, func(t *testing.T) {
			path := filepath.Join(dir, tool+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading %s: %v", path, err)
			}

			// Verify it is valid JSON.
			var raw map[string]interface{}
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Fatalf("invalid JSON in %s: %v", tool, err)
			}

			// Parse into structured schema.
			var schema jsonSchema
			if err := json.Unmarshal(data, &schema); err != nil {
				t.Fatalf("cannot parse schema structure for %s: %v", tool, err)
			}

			// Validate $schema field.
			if schema.Schema != "http://json-schema.org/draft-07/schema#" {
				t.Errorf("%s: expected draft-07 schema, got %q", tool, schema.Schema)
			}

			// Validate type is "object".
			if schema.Type != "object" {
				t.Errorf("%s: expected type 'object', got %q", tool, schema.Type)
			}

			// Validate title is non-empty.
			if schema.Title == "" {
				t.Errorf("%s: title must not be empty", tool)
			}

			// Validate description is non-empty.
			if schema.Description == "" {
				t.Errorf("%s: description must not be empty", tool)
			}

			// Validate action is required.
			if len(schema.Required) == 0 {
				t.Errorf("%s: must have required fields", tool)
			}

			if noActionTools[tool] {
				for _, r := range schema.Required {
					if r == "action" {
						t.Errorf("%s: no-action tool must not require action", tool)
					}
				}
				properties, ok := raw["properties"].(map[string]interface{})
				if !ok {
					t.Errorf("%s: properties must be an object", tool)
				} else if _, ok := properties["action"]; ok {
					t.Errorf("%s: no-action tool must not declare action property", tool)
				}
				if _, ok := raw["oneOf"]; ok {
					t.Errorf("%s: no-action tool must not declare oneOf action variants", tool)
				}
				return
			}

			foundAction := false
			for _, r := range schema.Required {
				if r == "action" {
					foundAction = true
					break
				}
			}
			if !foundAction {
				t.Errorf("%s: 'action' must be in required list", tool)
			}

			// Validate action property exists with enum values.
			if schema.Properties.Action.Type != "string" {
				t.Errorf("%s: action property type should be 'string', got %q", tool, schema.Properties.Action.Type)
			}
			if len(schema.Properties.Action.Enum) == 0 {
				t.Errorf("%s: action property must have enum values", tool)
			}

			// Validate oneOf is present and has entries.
			if len(schema.OneOf) == 0 {
				t.Errorf("%s: oneOf must have at least one entry", tool)
			}

			// Validate each oneOf entry has an action const and required list.
			for i, entry := range schema.OneOf {
				entryData, err := json.Marshal(entry)
				if err != nil {
					t.Errorf("%s: oneOf[%d]: cannot marshal entry: %v", tool, i, err)
					continue
				}

				var parsed oneOfEntry
				if err := json.Unmarshal(entryData, &parsed); err != nil {
					t.Errorf("%s: oneOf[%d]: cannot parse entry: %v", tool, i, err)
					continue
				}

				// Each entry must have an action property with a const value.
				actionProp, ok := parsed.Properties["action"]
				if !ok {
					t.Errorf("%s: oneOf[%d]: missing action property", tool, i)
					continue
				}
				actionMap, ok := actionProp.(map[string]interface{})
				if !ok {
					t.Errorf("%s: oneOf[%d]: action property is not an object", tool, i)
					continue
				}
				constVal, ok := actionMap["const"]
				if !ok {
					t.Errorf("%s: oneOf[%d]: action property missing 'const' field", tool, i)
					continue
				}
				constStr, ok := constVal.(string)
				if !ok || constStr == "" {
					t.Errorf("%s: oneOf[%d]: action const must be a non-empty string", tool, i)
					continue
				}

				// Each entry must have "action" in its required list.
				foundAction := false
				for _, r := range parsed.Required {
					if r == "action" {
						foundAction = true
						break
					}
				}
				if !foundAction {
					t.Errorf("%s: oneOf[%d] (action=%s): 'action' must be in required list", tool, i, constStr)
				}
			}

			// Verify the number of oneOf entries matches the action enum count.
			if len(schema.OneOf) != len(schema.Properties.Action.Enum) {
				t.Errorf("%s: oneOf count (%d) does not match action enum count (%d)",
					tool, len(schema.OneOf), len(schema.Properties.Action.Enum))
			}
		})
	}
}

func TestToolSchemasNoPlaceholders(t *testing.T) {
	dir := schemasDir(t)

	for _, tool := range expectedTools {
		t.Run(tool, func(t *testing.T) {
			path := filepath.Join(dir, tool+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading %s: %v", path, err)
			}
			content := string(data)

			// Check for placeholder values.
			placeholders := []string{"TODO", "placeholder", "FIXME", "XXX"}
			for _, ph := range placeholders {
				if contains(content, ph) {
					t.Errorf("%s: contains placeholder %q", tool, ph)
				}
			}
		})
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchString(s, substr)
}

func searchString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestToolSchemasValidateInputs(t *testing.T) {
	dir := schemasDir(t)

	// Validate sample inputs can be parsed against action enums.
	testCases := []struct {
		tool   string
		action string
	}{
		{"tasks", "list"},
		{"tasks", "create"},
		{"tasks", "claim"},
		{"tasks", "batch"},
		{"projects", "list"},
		{"projects", "create"},
		{"releases", "list"},
		{"releases", "review"},
		{"epics", "create"},
		{"journeys", "create"},
		{"designs", "create"},
		{"designs", "review"},
		{"decisions", "create"},
		{"decisions", "search"},
		{"knowledge", "decide"},
		{"knowledge", "get"},
		{"knowledge", "search"},
		{"knowledge", "relate"},
	}

	for _, tc := range testCases {
		t.Run(tc.tool+"/"+tc.action, func(t *testing.T) {
			path := filepath.Join(dir, tc.tool+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading %s: %v", path, err)
			}

			var schema jsonSchema
			if err := json.Unmarshal(data, &schema); err != nil {
				t.Fatalf("parsing %s: %v", tc.tool, err)
			}

			// Verify the action exists in the enum.
			found := false
			for _, a := range schema.Properties.Action.Enum {
				if a == tc.action {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s: action %q not found in enum %v", tc.tool, tc.action, schema.Properties.Action.Enum)
			}

			// Verify a oneOf entry exists for this action.
			foundOneOf := false
			for _, entry := range schema.OneOf {
				entryData, _ := json.Marshal(entry)
				var parsed oneOfEntry
				if err := json.Unmarshal(entryData, &parsed); err != nil {
					continue
				}
				actionProp, ok := parsed.Properties["action"]
				if !ok {
					continue
				}
				actionMap, ok := actionProp.(map[string]interface{})
				if !ok {
					continue
				}
				if constVal, ok := actionMap["const"].(string); ok && constVal == tc.action {
					foundOneOf = true
					break
				}
			}
			if !foundOneOf {
				t.Errorf("%s: no oneOf entry found for action %q", tc.tool, tc.action)
			}
		})
	}
}

func TestKnowledgeSchemaDoesNotExposeDelete(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(schemasDir(t), "knowledge.json"))
	if err != nil {
		t.Fatalf("read knowledge schema: %v", err)
	}
	var schema jsonSchema
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse knowledge schema: %v", err)
	}
	for _, action := range schema.Properties.Action.Enum {
		if action == "delete" {
			t.Fatal("knowledge schema must not expose a delete action")
		}
	}
}

func TestDesignCreateActionsExposeAgentID(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(schemasDir(t), "designs.json"))
	if err != nil {
		t.Fatalf("reading designs schema: %v", err)
	}
	var schema jsonSchema
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parsing designs schema: %v", err)
	}

	want := map[string]bool{"create": false, "store": false}
	for _, raw := range schema.OneOf {
		entryData, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("marshal oneOf entry: %v", err)
		}
		var entry oneOfEntry
		if err := json.Unmarshal(entryData, &entry); err != nil {
			t.Fatalf("parse oneOf entry: %v", err)
		}
		action, _ := entry.Properties["action"].(map[string]interface{})["const"].(string)
		if _, tracked := want[action]; tracked {
			_, present := entry.Properties["agent_id"]
			want[action] = present
		}
	}
	for action, present := range want {
		if !present {
			t.Errorf("designs %s schema does not expose agent_id", action)
		}
	}
}

// TestReleasesUpdateDeclaresBypassParams guards the operator bypass surface on
// the releases update branch. These params drive the proxy-generated
// `weft releases update` flags (--allow-skip-code-review/--operator/
// --bypass-reason/--force) that make the
// deploy-time code-review bypass reachable from the CLI. Dropping them from the
// schema would silently remove the only deploy path whose cwd the git_state
// subcheck reads from the operator's checkout.
func TestReleasesUpdateDeclaresBypassParams(t *testing.T) {
	dir := schemasDir(t)
	data, err := os.ReadFile(filepath.Join(dir, "releases.json"))
	if err != nil {
		t.Fatalf("reading releases schema: %v", err)
	}
	var schema jsonSchema
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parsing releases schema: %v", err)
	}

	var updateProps map[string]interface{}
	for _, entry := range schema.OneOf {
		entryData, _ := json.Marshal(entry)
		var parsed oneOfEntry
		if err := json.Unmarshal(entryData, &parsed); err != nil {
			continue
		}
		actionProp, ok := parsed.Properties["action"].(map[string]interface{})
		if !ok {
			continue
		}
		if constVal, _ := actionProp["const"].(string); constVal == "update" {
			updateProps = parsed.Properties
			break
		}
	}
	if updateProps == nil {
		t.Fatal("releases schema: no update branch found")
	}

	for _, prop := range []struct {
		name string
		typ  string
	}{
		{"allow_skip_code_review", "boolean"},
		{"operator", "string"},
		{"bypass_reason", "string"},
		{"force", "boolean"},
	} {
		def, ok := updateProps[prop.name].(map[string]interface{})
		if !ok {
			t.Errorf("releases update branch missing %q property", prop.name)
			continue
		}
		if got, _ := def["type"].(string); got != prop.typ {
			t.Errorf("releases update %q type = %q, want %q", prop.name, got, prop.typ)
		}
	}
}

func TestGateEvaluationsActionSchema(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(schemasDir(t), "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties properties   `json:"properties"`
		OneOf      []oneOfEntry `json:"oneOf"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, action := range schema.Properties.Action.Enum {
		if action == "list_gate_evaluations" {
			found = true
		}
	}
	if !found {
		t.Fatal("tasks schema does not advertise list_gate_evaluations")
	}
	for _, branch := range schema.OneOf {
		action, _ := branch.Properties["action"].(map[string]any)
		if action["const"] != "list_gate_evaluations" {
			continue
		}
		required := false
		for _, key := range branch.Required {
			if key == "task_id" {
				required = true
			}
		}
		if !required {
			t.Fatal("gate evaluations must require task_id")
		}
		limit := branch.Properties["limit"].(map[string]any)
		if limit["default"] != float64(50) || limit["maximum"] != float64(200) {
			t.Fatalf("pagination limits: %v", limit)
		}
		return
	}
	t.Fatal("gate evaluations schema branch missing")
}

func TestQueueReadActionSchema(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(schemasDir(t), "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties properties   `json:"properties"`
		OneOf      []oneOfEntry `json:"oneOf"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range schema.Properties.Action.Enum {
		if a == "list_queue" {
			found = true
		}
	}
	if !found {
		t.Fatal("tasks schema does not advertise list_queue")
	}
	for _, branch := range schema.OneOf {
		action, _ := branch.Properties["action"].(map[string]any)
		if action["const"] != "list_queue" {
			continue
		}
		for _, key := range []string{"project_id", "all_projects", "task_id", "state", "limit", "offset"} {
			if _, ok := branch.Properties[key]; !ok {
				t.Errorf("missing parameter %s", key)
			}
		}
		limit := branch.Properties["limit"].(map[string]any)
		if limit["default"] != float64(50) || limit["minimum"] != float64(1) || limit["maximum"] != float64(200) {
			t.Fatalf("limits: %v", limit)
		}
		if len(branch.Required) != 1 || branch.Required[0] != "action" {
			t.Fatalf("unexpected required: %v", branch.Required)
		}
		return
	}
	t.Fatal("list_queue branch absent")
}
