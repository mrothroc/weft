package mcp

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"
	hostplugin "wefthq.dev/weft/internal/plugin"
)

func readActionFixture(t testing.TB, path string) map[string]any {
	t.Helper()
	root, err := os.OpenRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fixturePath, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(rootPath, fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(root.FS(), filepath.ToSlash(rel))
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func listedActionTool(t testing.TB, schema map[string]any, description string) map[string]any {
	t.Helper()
	srv := server.NewMCPServer("fixture", "test", server.WithToolCapabilities(false))
	tool := NewPluginProxyTool("example", description, FlattenPluginSchema(schema), nil, "tools", 0)
	srv.AddTool(tool.Definition(), tool.Handle)
	response := srv.HandleMessage(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire.Result.Tools) != 1 {
		t.Fatalf("tools/list: %s", data)
	}
	return wire.Result.Tools[0]
}

func actionDescription(t testing.TB, schema map[string]any, description string) string {
	t.Helper()
	return listedActionTool(t, schema, description)["description"].(string)
}

func TestPluginActionDescriptionToolsListFromDeclaredSchemas(t *testing.T) {
	for _, path := range []string{
		"../../plugins/weft-local/schemas/tasks.json",
		"../plugin/bundled/staged/weft-local/schemas/tasks.json",
	} {
		t.Run(path, func(t *testing.T) {
			schema := readActionFixture(t, path)
			description := actionDescription(t, schema, "Original plugin guidance")
			if !strings.HasPrefix(description, "Original plugin guidance\n\n") {
				t.Fatalf("plugin text/signatures missing: %s", description)
			}
			for _, signature := range []string{"get(task_id:string)", "delete(task_id:string)", "update(task_id:string)"} {
				if !strings.Contains(description, signature) {
					t.Errorf("tools/list description missing required signature %s", signature)
				}
			}
			views := ActionSchemasByName(schema)
			for action, view := range views {
				props := view["properties"].(map[string]any)
				var fields []string
				for _, raw := range view["required"].([]any) {
					name := raw.(string)
					if name != "action" {
						fields = append(fields, name+":"+props[name].(map[string]any)["type"].(string))
					}
				}
				sort.Strings(fields)
				signature := action + "(" + strings.Join(fields, ",") + ")"
				if !strings.Contains(description, signature) {
					t.Errorf("missing schema-derived %s in %s", signature, description)
				}
			}
			if strings.Count(description, "); ")+1 != len(views) {
				t.Error("action count differs from declaration")
			}
			emitted := listedActionTool(t, schema, "Original plugin guidance")["inputSchema"].(map[string]any)
			required := emitted["required"].([]any)
			if len(required) != 1 || required[0] != "action" {
				t.Fatalf("branch requirements promoted to root: %v", required)
			}
		})
	}
}

func TestPluginActionDescriptionSchemaMutationChangesToolsList(t *testing.T) {
	schema := readActionFixture(t, "testdata/cloud_action_schema.json")
	original := actionDescription(t, schema, "Fixture")
	data, _ := json.Marshal(schema)
	var mutated map[string]any
	if err := json.Unmarshal(data, &mutated); err != nil {
		t.Fatal(err)
	}
	branch := mutated["oneOf"].([]any)[0].(map[string]any)
	branch["required"] = append(branch["required"].([]any), "proof_token")
	props := branch["properties"].(map[string]any)
	props["proof_token"] = map[string]any{"type": "string"}
	for _, kind := range []string{"string", "number"} {
		props["proof_token"].(map[string]any)["type"] = kind
		description := actionDescription(t, mutated, "Fixture")
		if description == original || !strings.Contains(description, "proof_token:"+kind) {
			t.Fatalf("schema mutation did not change discovery: %s", description)
		}
		if strings.Count(description, "proof_token:") != 1 {
			t.Fatal("mutation spread to unrelated actions")
		}
	}
	branch["required"] = branch["required"].([]any)[:2]
	if got := actionDescription(t, mutated, "Fixture"); got != original {
		t.Fatalf("removed requirement retained: %s", got)
	}
	if got := actionDescription(t, schema, "Fixture"); got != original {
		t.Fatal("original mutated")
	}
	local := loadMCPToolSchema(t, "tasks")
	found := false
	for _, raw := range local["oneOf"].([]any) {
		b := raw.(map[string]any)
		if b["properties"].(map[string]any)["action"].(map[string]any)["const"] != "complete" {
			continue
		}
		found = true
		b["required"] = []any{"action", "agent_id", "task_id"}
		optional := actionDescription(t, local, "Fixture")
		b["required"] = append(b["required"].([]any), "summary")
		required := actionDescription(t, local, "Fixture")
		if optional == required || strings.Contains(optional, "summary:string") || !strings.Contains(required, "summary:string") {
			t.Fatal("summary requiredness did not follow branch mutation")
		}
	}
	if !found {
		t.Fatal("tasks schema has no oneOf branch with action const \"complete\": the requiredness mutation never ran")
	}
}

func TestPluginActionDescriptionCloudFixtureToolsList(t *testing.T) {
	schema := readActionFixture(t, "testdata/cloud_action_schema.json")
	description := actionDescription(t, schema, "Cloud-shaped fixture")
	for _, want := range []string{
		"claim(agent_id:string,context:string,task_id:string)",
		"complete(agent_id:string,context:string,summary:string,task_id:string)",
		"log_progress(agent_id:string,context:string,percentage:number,task_id:string)",
		`create(context:string,mode:string{"safe"},any(journey_id:string|project_id:string))`,
		"choose(context:string,one((left:string,right:boolean)|summary:string))",
	} {
		if !strings.Contains(description, want) {
			t.Errorf("missing %s: %s", want, description)
		}
	}
}

func TestPluginActionDescriptionBundledCorpusBudget(t *testing.T) {
	root := "../plugin/bundled/staged/weft-local"
	data, err := os.ReadFile(filepath.Join(root, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := hostplugin.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range manifest.Bundle.Tools {
		schema := readActionFixture(t, filepath.Join(root, decl.SchemaPath))
		description := actionDescription(t, schema, decl.Description)
		if !strings.HasPrefix(description, decl.Description) {
			t.Errorf("%s lost guidance", decl.Name)
		}
		if len(description) > 2048 {
			t.Errorf("%s exceeds budget: %d", decl.Name, len(description))
		}
		t.Logf("DESCRIPTION_LENGTH %s %d %d", decl.Name, len(decl.Description), len(description))
		t.Logf("DESCRIPTION_TEXT %s %q", decl.Name, description)
	}
}
