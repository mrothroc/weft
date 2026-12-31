package pluginproxy

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// cloudTasksUpdateSchema mirrors the installed cloud tasks update surface that
// motivated the merge fix: status is a top-level const while update_fields also
// declares status, so nestedFlagTargets routes --status under update_fields.
func cloudTasksUpdateSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []any{"action", "task_id"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"update"}},
		},
		"oneOf": []any{map[string]any{
			"properties": map[string]any{
				"action":   map[string]any{"const": "update"},
				"task_id":  map[string]any{"type": "string"},
				"agent_id": map[string]any{"type": "string"},
				"status":   map[string]any{"type": "string", "const": "in_progress"},
				"reason":   map[string]any{"type": "string"},
				"update_fields": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string"},
						"name":        map[string]any{"type": "string"},
						"status":      map[string]any{"type": "string"},
					},
				},
			},
			"required": []any{"action", "task_id"},
		}},
	}
}

func registerToolForTest(t *testing.T, schema map[string]any, transport plugin.Transport) *cobra.Command {
	t.Helper()
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{{
		Name:          "tasks",
		Description:   "Tasks fixture",
		Schema:        mcp.FlattenPluginSchema(schema),
		ActionSchemas: mcp.ActionSchemasByName(schema),
		Component:     "tools",
		Timeout:       time.Second,
		OwnerPlugin:   "fixture",
		Transport:     transport,
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return root
}

func runTasksCommand(t *testing.T, schema map[string]any, args ...string) (map[string]any, string, string, error) {
	t.Helper()
	transport := &fakeTransport{}
	root := registerToolForTest(t, schema, transport)
	stdout, stderr, err := executeCommand(t, root, append([]string{"tasks"}, args...)...)
	if err != nil {
		return nil, stdout, stderr, err
	}
	if transport.lastReq == nil {
		t.Fatalf("no request captured for args %v", args)
	}
	return decodeToolEnvelope(t, transport.lastReq.Params).Arguments, stdout, stderr, nil
}

func taskTestSchemas(t *testing.T) map[string]map[string]any {
	t.Helper()
	schemas := map[string]map[string]any{
		"local": loadWeftLocalToolSchema(t, "tasks"),
		"cloud": cloudTasksUpdateSchema(),
	}
	if path := os.Getenv("CLOUD_SCHEMA"); path != "" {
		raw, err := os.ReadFile(path) // #nosec G703 -- Read-only schema fixture path supplied explicitly by the test operator via CLOUD_SCHEMA.
		if err != nil {
			t.Fatalf("read CLOUD_SCHEMA %s: %v", path, err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("parse CLOUD_SCHEMA %s: %v", path, err)
		}
		schemas["cloud"] = schema
	}
	return schemas
}

func TestStatusWithUpdateFields(t *testing.T) {
	schemas := taskTestSchemas(t)
	for owner, schema := range schemas {
		for name, tc := range map[string]struct {
			extra      []string
			wantStatus string
			wantDesc   string
		}{
			"status alone": {
				wantStatus: "in_progress",
			},
			"with update-fields": {
				extra:      []string{"--update-fields", `{"description":"d"}`},
				wantStatus: "in_progress",
				wantDesc:   "d",
			},
			"update-fields before status": {
				extra:      []string{"--update-fields", `{"description":"d"}`},
				wantStatus: "in_progress",
				wantDesc:   "d",
			},
			"with json": {
				extra:      []string{"--json", `{"update_fields":{"description":"d"}}`},
				wantStatus: "in_progress",
				wantDesc:   "d",
			},
			"update-fields alone": {
				extra:    []string{"--update-fields", `{"description":"d"}`},
				wantDesc: "d",
			},
		} {
			t.Run(owner+"/"+name, func(t *testing.T) {
				args := []string{"update", "--task-id", "T", "--agent-id", "a", "--status", "in_progress"}
				if name == "update-fields before status" {
					args = []string{"update", "--task-id", "T", "--agent-id", "a", "--update-fields", `{"description":"d"}`, "--status", "in_progress"}
				} else if name == "update-fields alone" {
					args = []string{"update", "--task-id", "T", "--agent-id", "a", "--update-fields", `{"description":"d"}`}
				} else if len(tc.extra) > 0 {
					args = append(args, tc.extra...)
				}
				got, stdout, stderr, err := runTasksCommand(t, schema, args...)
				if err != nil {
					t.Fatalf("execute: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
				}
				uf, _ := got["update_fields"].(map[string]any)
				gotStatus := uf["status"]
				if gotStatus == nil {
					gotStatus = got["status"]
				}
				if tc.wantStatus == "" {
					if gotStatus != nil {
						t.Errorf("status unexpectedly present: %v; captured=%#v", gotStatus, got)
					}
				} else if gotStatus != tc.wantStatus {
					t.Errorf("status = %v, want %v; captured=%#v", gotStatus, tc.wantStatus, got)
				}
				if tc.wantDesc != "" && uf["description"] != tc.wantDesc {
					t.Errorf("description = %v, want %v; captured=%#v", uf["description"], tc.wantDesc, got)
				}
			})
		}
	}
}

func TestStatusAndUpdateFieldsConflict(t *testing.T) {
	schemas := taskTestSchemas(t)
	for owner, schema := range schemas {
		t.Run(owner+"/different values refused", func(t *testing.T) {
			for _, args := range [][]string{
				{"update", "--task-id", "T", "--agent-id", "a", "--status", "in_progress", "--update-fields", `{"status":"completed","description":"d"}`},
				{"update", "--task-id", "T", "--agent-id", "a", "--update-fields", `{"status":"completed","description":"d"}`, "--status", "in_progress"},
			} {
				_, _, _, err := runTasksCommand(t, schema, args...)
				if err == nil {
					t.Fatalf("expected conflict error for %v", args)
				}
				msg := err.Error()
				if !strings.Contains(msg, "--status") || !strings.Contains(msg, "--update-fields") {
					t.Fatalf("conflict error must name both flags; got %q", msg)
				}
			}
		})
		t.Run(owner+"/equal values pass", func(t *testing.T) {
			for _, args := range [][]string{
				{"update", "--task-id", "T", "--agent-id", "a", "--status", "in_progress", "--update-fields", `{"status":"in_progress","description":"d"}`},
				{"update", "--task-id", "T", "--agent-id", "a", "--update-fields", `{"status":"in_progress","description":"d"}`, "--status", "in_progress"},
			} {
				got, stdout, stderr, err := runTasksCommand(t, schema, args...)
				if err != nil {
					t.Fatalf("equal values should pass: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
				}
				uf, _ := got["update_fields"].(map[string]any)
				if uf["status"] != "in_progress" || uf["description"] != "d" {
					t.Fatalf("merged update_fields = %#v", got)
				}
			}
		})
	}
}

// TestNestedFlagMergesUnderObjectRegardlessOfBindingOrder covers both binding
// iterations: object property before the nested flag and after it.
func TestNestedFlagMergesUnderObjectRegardlessOfBindingOrder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		objectName string
		childName  string
	}{
		{name: "object binds first", objectName: "a_fields", childName: "z_flag"},
		{name: "child binds first", objectName: "z_fields", childName: "a_flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := map[string]any{
				"type": "object",
				"properties": map[string]any{
					tc.childName: map[string]any{"type": "string"},
					tc.objectName: map[string]any{
						"type": "object",
						"properties": map[string]any{
							tc.childName: map[string]any{"type": "string"},
							"other":      map[string]any{"type": "string"},
						},
					},
				},
			}
			objectFlag := "--" + strings.ReplaceAll(tc.objectName, "_", "-")
			childFlag := "--" + strings.ReplaceAll(tc.childName, "_", "-")
			for _, args := range [][]string{
				{objectFlag, `{"other":"o"}`, childFlag, "v"},
				{childFlag, "v", objectFlag, `{"other":"o"}`},
			} {
				transport := &fakeTransport{}
				root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
				if err := Register(root, []app.ActiveBundleTool{testTool(schema, transport)}); err != nil {
					t.Fatal(err)
				}
				if _, stderr, err := executeCommand(t, root, append([]string{"probe"}, args...)...); err != nil {
					t.Fatalf("execute %v: %v\nstderr=%s", args, err, stderr)
				}
				envelope := decodeToolEnvelope(t, transport.lastReq.Params)
				obj, _ := envelope.Arguments[tc.objectName].(map[string]any)
				if obj[tc.childName] != "v" || obj["other"] != "o" {
					t.Fatalf("args %v merged object = %#v, want child v and other o", args, envelope.Arguments)
				}
			}
			_, _, _, err := runBareTool(t, schema, objectFlag, `{"`+tc.childName+`":"a"}`, childFlag, "b")
			if err == nil {
				t.Fatal("expected conflict between object flag and nested flag")
			}
			if !strings.Contains(err.Error(), objectFlag) || !strings.Contains(err.Error(), childFlag) {
				t.Fatalf("conflict error must name both flags %s and %s; got %q", objectFlag, childFlag, err)
			}
		})
	}
}

func runBareTool(t *testing.T, schema map[string]any, args ...string) (map[string]any, string, string, error) {
	t.Helper()
	transport := &fakeTransport{}
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{testTool(schema, transport)}); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := executeCommand(t, root, append([]string{"probe"}, args...)...)
	if err != nil {
		return nil, stdout, stderr, err
	}
	return decodeToolEnvelope(t, transport.lastReq.Params).Arguments, stdout, stderr, nil
}
