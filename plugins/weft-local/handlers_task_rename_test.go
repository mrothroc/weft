package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// renameTransport can only call the explicitly supplied temporary SQLite plugin.
// It never discovers plugins, reads user config, or launches the host binary.
type renameTransport struct {
	p *Plugin
	t *testing.T
}

func (r renameTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	var envelope struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &envelope); err != nil {
		return nil, err
	}
	r.t.Logf("wire: %s", envelope.Arguments)
	result, err := r.p.HandleRequest(ctx, envelope.Tool, envelope.Arguments)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Type: plugin.TypeResponse, Result: result, RequestID: req.RequestID}, nil
}
func (r renameTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (r renameTransport) Close() error { return nil }

func taskRenameSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("schemas/tasks.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestTaskRenameCLIReadBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"name_flag", []string{"--name", "RENAMED", "--description", "positive control"}},
		{"update_fields", []string{"--update-fields", `{"name":"RENAMED","description":"positive control"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlugin(t)
			ctx := context.Background()
			project, err := p.services.entity.Projects.Create(ctx, model.CreateProject{Name: "rename test"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := p.services.entity.Tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "ORIGINAL", Description: "original description"})
			if err != nil {
				t.Fatal(err)
			}
			schema := taskRenameSchema(t)
			// A fresh Cobra tree for each invocation avoids retaining changed flags.
			run := func(args ...string) []byte {
				t.Helper()
				root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
				var out bytes.Buffer
				root.SetOut(&out)
				root.SetErr(&out)
				if err := pluginproxy.Register(root, []app.ActiveBundleTool{{
					Name: "tasks", OwnerPlugin: "weft-local", Component: "tools",
					Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema),
					Transport: renameTransport{p: p, t: t},
				}}); err != nil {
					t.Fatal(err)
				}
				root.SetArgs(args)
				if err := root.ExecuteContext(ctx); err != nil {
					t.Fatalf("execute %v: %v\n%s", args, err, &out)
				}
				return out.Bytes()
			}
			run(append([]string{"tasks", "update", "--task-id", task.ID}, tc.flags...)...)
			// Discard the update response. Read persisted state via a separate tasks get.
			raw := run("tasks", "get", "--task-id", task.ID)
			var got struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode get: %v: %s", err, raw)
			}
			if got.Description != "positive control" {
				t.Fatalf("positive control description = %q", got.Description)
			}
			t.Logf("positive control persisted: description=%q", got.Description)
			if got.Name != "RENAMED" {
				t.Fatalf("separate tasks get: name = %q, want RENAMED after requested rename", got.Name)
			}
			t.Logf("separate tasks get: name=%q", got.Name)
		})
	}
}
