package pluginproxy

import (
	"bytes"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
)

func TestRetiredToolParametersNeverReachTransport(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tool  string
		flags []string
		args  map[string]any
	}{
		{"archived", "releases", []string{"list", "--include-archived=false"}, map[string]any{"action": "list", "include_archived": false}},
		{"design", "designs", []string{"create", "--task-id", "T", "--problem-analysis", "draft", "--content", "old"}, map[string]any{"action": "create", "task_id": "T", "problem_analysis": "draft", "content": nil}},
		{"task name", "tasks", []string{"create", "--name", "canonical", "--title", "old"}, map[string]any{"action": "create", "name": "canonical", "title": nil}},
		{"flat raw", "tasks", []string{"update", "--task-id", "T", "--json", `{"assigned_to":null}`}, map[string]any{"action": "update", "task_id": "T", "assigned_to": nil}},
		{"nested raw", "tasks", []string{"update", "--task-id", "T", "--update-fields", `{"title":"old","name":"canonical"}`}, map[string]any{"action": "update", "task_id": "T", "update_fields": map[string]any{"title": "old", "name": "canonical"}}},
		{"nested assignment", "tasks", []string{"batch", "--filter", `{"project_id":"P"}`, "--update-fields", `{"assigned_to":null}`}, map[string]any{"action": "batch", "filter": map[string]any{"project_id": "P"}, "update_fields": map[string]any{"assigned_to": nil}}},
	} {
		t.Run(tc.name+"/CLI", func(t *testing.T) {
			transport := &fakeTransport{}
			err := runVocabularyCLI(t, tc.tool, transport, tc.flags)
			if transport.lastReq != nil {
				t.Fatalf("CLI forwarded retired input: %s", transport.lastReq.Params)
			}
			if err == nil {
				t.Fatal("CLI accepted retired input")
			}
		})
		t.Run(tc.name+"/MCP", func(t *testing.T) {
			transport := &fakeTransport{}
			result, err := newVocabularyMCP(t, tc.tool, transport).Handle(t.Context(), callRequest(tc.tool, tc.args))
			if transport.lastReq != nil {
				t.Fatalf("MCP forwarded retired input: %s", transport.lastReq.Params)
			}
			if err != nil || result == nil || !result.IsError {
				t.Fatalf("MCP result=%v err=%v, want explicit refusal", result, err)
			}
		})
	}
}

func TestCanonicalToolParametersReachTransport(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		flags []string
		args  map[string]any
		want  string
	}{
		{"releases", []string{"list", "--all-statuses=false", "--output-format", "json"}, map[string]any{"action": "list", "all_statuses": false}, `"all_statuses":false`},
		{"designs", []string{"create", "--task-id", "T", "--problem-analysis", "<literal>content</literal>", "--proposed-solution", "S", "--technical-decisions", "D", "--implementation-plan", "P", "--testing-strategy", "T", "--risk-assessment", "R"}, map[string]any{"action": "create", "task_id": "T", "problem_analysis": "<literal>content</literal>", "proposed_solution": "S", "technical_decisions": "D", "implementation_plan": "P", "testing_strategy": "T", "risk_assessment": "R"}, `"technical_decisions":"D"`},
		{"designs", []string{"store", "--task-id", "T", "--problem-analysis", "draft"}, map[string]any{"action": "store", "task_id": "T", "problem_analysis": "draft"}, `"problem_analysis":"draft"`},
		{"designs", []string{"update", "--design-id", "D", "--problem-analysis", "edit"}, map[string]any{"action": "update", "id": "D", "problem_analysis": "edit"}, `"problem_analysis":"edit"`},
		{"tasks", []string{"create", "--name", "canonical", "--assigned-agent", "worker"}, map[string]any{"action": "create", "name": "canonical", "assigned_agent": "worker"}, `"assigned_agent":"worker"`},
		{"tasks", []string{"update", "--id", "T", "--name", "canonical"}, map[string]any{"action": "update", "id": "T", "update_fields": map[string]any{"name": "canonical"}}, `"update_fields":{"name":"canonical"}`},
		{"tasks", []string{"get", "--task-id", "T"}, map[string]any{"action": "get", "task_id": "T"}, `"task_id":"T"`},
		{"decisions", []string{"create", "--project-id", "P", "--title", "A decision", "--type", "technical", "--rationale", "fixture", "--decided-by", "human"}, map[string]any{"action": "create", "title": "A decision"}, `"title":"A decision"`},
	} {
		t.Run(tc.tool+"/"+tc.flags[0], func(t *testing.T) {
			cli := &fakeTransport{}
			if err := runVocabularyCLI(t, tc.tool, cli, tc.flags); err != nil {
				t.Fatal(err)
			}
			mcpTransport := &fakeTransport{}
			res, err := newVocabularyMCP(t, tc.tool, mcpTransport).Handle(t.Context(), callRequest(tc.tool, tc.args))
			if err != nil || res == nil || res.IsError {
				t.Fatalf("MCP result=%v err=%v", res, err)
			}
			for _, got := range []*fakeTransport{cli, mcpTransport} {
				if got.lastReq == nil || !strings.Contains(string(got.lastReq.Params), tc.want) {
					t.Fatalf("expected %s, got %#v", tc.want, got.lastReq)
				}
				t.Logf("outgoing request: %s", got.lastReq.Params)
			}
		})
	}
}

func newVocabularyMCP(t *testing.T, tool string, transport *fakeTransport) *mcp.PluginProxyTool {
	return mcp.NewPluginProxyTool(tool, tool, loadWeftLocalToolSchema(t, tool), transport, "tools", 0)
}

func callRequest(tool string, args map[string]any) gomcp.CallToolRequest {
	req := gomcp.CallToolRequest{}
	req.Params.Name, req.Params.Arguments = tool, args
	return req
}

func runVocabularyCLI(t *testing.T, tool string, transport *fakeTransport, flags []string) error {
	t.Helper()
	schema := loadWeftLocalToolSchema(t, tool)
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	if err := Register(root, []app.ActiveBundleTool{{
		Name: tool, Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema),
		Component: "tools", OwnerPlugin: "weft-local", Transport: transport,
	}}); err != nil {
		t.Fatal(err)
	}
	root.SetArgs(append([]string{tool}, flags...))
	err := root.ExecuteContext(t.Context())
	if err != nil {
		t.Logf("CLI result: %v %s", err, output.String())
	}
	return err
}
