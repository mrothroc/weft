package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func TestMCP_ToolInputSchemasAnthropicContract(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	expectedProps := expectedWeftLocalToolProperties(t)

	for _, tool := range e2eutil.ListMCPTools(t, s) {
		schema := tool.InputSchema
		if schema == nil {
			t.Errorf("%s inputSchema is missing", tool.Name)
			continue
		}

		for _, keyword := range []string{"oneOf", "allOf", "anyOf"} {
			if _, ok := schema[keyword]; ok {
				t.Errorf("%s inputSchema has top-level %s; Anthropic rejects top-level schema combinators", tool.Name, keyword)
			}
		}

		if got, _ := schema["type"].(string); got != "object" {
			t.Errorf("%s inputSchema.type = %q, want object", tool.Name, got)
		}

		props, ok := schema["properties"].(map[string]any)
		if !ok || len(props) == 0 {
			t.Errorf("%s inputSchema.properties missing or empty: %v", tool.Name, schema["properties"])
			continue
		}

		if action, ok := props["action"].(map[string]any); ok {
			if enum, ok := action["enum"].([]any); ok && len(enum) > 0 && len(props) == 1 {
				t.Errorf("%s exposes an action enum but no per-action fields at the top level", tool.Name)
			}
		}

		for _, want := range expectedProps[tool.Name] {
			if _, ok := props[want]; !ok {
				t.Errorf("%s inputSchema.properties missing %q from shipped plugin schema; got keys %v", tool.Name, want, sortedMapKeys(props))
			}
		}
	}
}

func expectedWeftLocalToolProperties(t *testing.T) map[string][]string {
	t.Helper()

	schemaDir := filepath.Join(e2eutil.FindRepoRoot(), "plugins", "weft-local", "schemas")
	entries, err := os.ReadDir(schemaDir)
	if err != nil {
		t.Fatalf("read weft-local schemas: %v", err)
	}

	byTool := make(map[string][]string)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}

		path := filepath.Join(schemaDir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}

		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}

		props := map[string]bool{}
		collectSchemaProperties(props, schema["properties"])
		if branches, ok := schema["oneOf"].([]any); ok {
			for _, branch := range branches {
				branchMap, ok := branch.(map[string]any)
				if !ok {
					continue
				}
				collectSchemaProperties(props, branchMap["properties"])
			}
		}

		toolName := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		byTool[toolName] = sortedBoolKeys(props)
	}

	return byTool
}

func collectSchemaProperties(out map[string]bool, raw any) {
	props, ok := raw.(map[string]any)
	if !ok {
		return
	}
	for name := range props {
		out[name] = true
	}
}

func sortedBoolKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedMapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func TestMCP_RoundTripTasksUpdateFieldsNeedsDesign(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Contract UpdateFields", "Needs design via update_fields")

	raw := s.CallTool("tasks", map[string]any{
		"action":        "update",
		"id":            taskID,
		"update_fields": map[string]any{"needs_design": true},
	})

	updated := e2eutil.MustToolJSONMap(t, raw)
	if updated["status"] != "needs_design" {
		t.Fatalf("tasks action=update update_fields={needs_design:true} status = %v, want needs_design", updated["status"])
	}
}

func TestMCP_RoundTripTasksListFilterReleaseID(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	projectRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Contract Filter",
	})
	project := e2eutil.MustToolJSONMap(t, projectRaw)
	projectID := e2eutil.StringField(t, project, "id")

	releaseOne := e2eutil.MustToolJSONMap(t, s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "filter-target",
	}))
	releaseTwo := e2eutil.MustToolJSONMap(t, s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "filter-other",
	}))
	releaseOneID := e2eutil.StringField(t, releaseOne, "id")
	releaseTwoID := e2eutil.StringField(t, releaseTwo, "id")

	s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseOneID,
		"name":       "target release task",
	})
	s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseTwoID,
		"name":       "other release task",
	})

	raw := s.CallTool("tasks", map[string]any{
		"action":     "list",
		"project_id": projectID,
		"filter":     map[string]any{"release_id": releaseOneID},
	})
	tasks := e2eutil.ExtractItems(t, e2eutil.MustToolText(t, raw))

	if len(tasks) != 1 {
		t.Fatalf("tasks action=list filter={release_id:%q} returned %d tasks, want 1: %v", releaseOneID, len(tasks), tasks)
	}
	if got := tasks[0]["release_id"]; got != releaseOneID {
		t.Fatalf("filtered task release_id = %v, want %s", got, releaseOneID)
	}
}

// A direct design approval is an audited operator override (KB 7d2472ed):
// without a named approver and a reason it is refused, and with them it is
// recorded as an override, never as a review.
func TestMCP_RoundTripDesignUpdateApprovedRequiresAuditedOverride(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Contract Design Approval", "Approve design through the audited override")
	created := e2eutil.MustToolJSONMap(t, s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": "e2e-mcp-contract-design-author"}, e2eutil.ValidDesignContent)))
	designID := e2eutil.StringField(t, created, "id")

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"no approver", map[string]any{}},
		{"approver without reason", map[string]any{"approver": "operator"}},
	} {
		args := map[string]any{"action": "update", "id": designID, "status": "approved"}
		for k, v := range tc.args {
			args[k] = v
		}
		refused := e2eutil.ParseToolResult(t, s.CallTool("designs", args))
		if !refused.IsError || len(refused.Content) == 0 || !strings.Contains(refused.Content[0].Text, "approval requires a named --approver and a nonblank --override-reason") {
			t.Fatalf("designs action=update status=approved (%s) = %+v, want the audited-override refusal", tc.name, refused)
		}
	}
	draft := e2eutil.MustToolJSONMap(t, s.CallTool("designs", map[string]any{"action": "get", "id": designID}))
	if draft["status"] != "draft" {
		t.Fatalf("design status after refused approvals = %v, want draft", draft["status"])
	}

	updated := e2eutil.MustToolJSONMap(t, s.CallTool("designs", map[string]any{
		"action":          "update",
		"id":              designID,
		"status":          "approved",
		"approver":        "operator",
		"override_reason": "review unavailable",
	}))
	if updated["status"] != "approved" || updated["approval_source"] != "operator_override" || updated["approved_by"] != "operator" {
		t.Fatalf("audited override approval: status=%v approval_source=%v approved_by=%v, want approved/operator_override/operator", updated["status"], updated["approval_source"], updated["approved_by"])
	}
	if v, ok := updated["reviewed_at"]; ok && v != nil && v != "" {
		t.Fatalf("an override is not a review, but reviewed_at = %v", v)
	}
}
