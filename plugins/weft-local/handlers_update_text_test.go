package weftlocal

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

var textUpdateEntities = []struct {
	tool, idKey, nameKey string
	optional             []string
}{
	{"releases", "release_id", "name", []string{"description"}},
	{"tasks", "task_id", "name", []string{"description", "acceptance_criteria"}},
	{"epics", "epic_id", "name", []string{"description", "acceptance_criteria"}},
	{"journeys", "journey_id", "name", []string{"description"}},
	{"projects", "project_id", "name", []string{"description"}},
}

func TestUpdateTextRefusesBlank(t *testing.T) {
	for _, tc := range textUpdateEntities {
		t.Run(tc.tool, func(t *testing.T) {
			p := testPlugin(t)
			id := seedTextUpdate(t, p, tc.tool, tc.nameKey, tc.optional)
			get := func() map[string]any {
				return callTextUpdateTool(t, p, tc.tool, map[string]any{"action": "get", tc.idKey: id})
			}
			before := get()
			for _, field := range append([]string{tc.nameKey}, tc.optional...) {
				for _, value := range []string{"", " \t\n\u2003"} {
					label := "empty"
					if value != "" {
						label = "whitespace"
					}
					t.Run(field+"/"+label, func(t *testing.T) {
						_, err := p.HandleRequest(t.Context(), tc.tool, mustMarshal(t, map[string]any{
							"action": "update", tc.idKey: id, field: value,
						}))
						requireTextRefusal(t, err, field)
						if after := get(); !reflect.DeepEqual(before, after) {
							t.Errorf("update %s=%q changed the record to %s (was %s)", field, value, mustMarshal(t, after), mustMarshal(t, before))
						}
					})
				}
			}
		})
	}
}

func TestUpdateTextExplicitClear(t *testing.T) {
	for _, tc := range textUpdateEntities {
		t.Run(tc.tool, func(t *testing.T) {
			p := testPlugin(t)
			id := seedTextUpdate(t, p, tc.tool, tc.nameKey, tc.optional)
			get := func() map[string]any {
				return callTextUpdateTool(t, p, tc.tool, map[string]any{"action": "get", tc.idKey: id})
			}
			before := get()
			for _, conflict := range []struct {
				field string
				value map[string]any
			}{
				{tc.nameKey, nil},
				{"unknown", nil},
				{"description", map[string]any{"description": "replace"}},
			} {
				args := map[string]any{"action": "update", tc.idKey: id, "clear_fields": []string{conflict.field}}
				for field, value := range conflict.value {
					args[field] = value
				}
				_, err := p.HandleRequest(t.Context(), tc.tool, mustMarshal(t, args))
				requireTextRefusal(t, err, conflict.field)
			}
			if after := get(); !reflect.DeepEqual(before, after) {
				t.Fatalf("invalid update changed record: %v", after)
			}

			if tc.tool == "tasks" {
				for _, field := range tc.optional {
					args := map[string]any{"action": "update", tc.idKey: id, "update_fields": map[string]string{field: ""}}
					_, err := p.HandleRequest(t.Context(), tc.tool, mustMarshal(t, args))
					requireTextRefusal(t, err, field)
					args["update_fields"] = map[string]string{field: "replace"}
					args["clear_fields"] = []string{field}
					_, err = p.HandleRequest(t.Context(), tc.tool, mustMarshal(t, args))
					requireTextRefusal(t, err, field)
				}
			}

			var schema map[string]any
			var stderr bytes.Buffer
			runCLI := func(flags ...string) error {
				stderr.Reset()
				root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
				root.SetOut(io.Discard)
				root.SetErr(&stderr)
				if err := pluginproxy.Register(root, []app.ActiveBundleTool{{
					Name: tc.tool, OwnerPlugin: "weft-local", Component: "tools",
					Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema),
					Transport: renameTransport{p: p, t: t},
				}}); err != nil {
					t.Fatal(err)
				}
				root.SetArgs(append([]string{tc.tool, "update", "--" + strings.ReplaceAll(tc.idKey, "_", "-"), id}, flags...))
				return root.ExecuteContext(t.Context())
			}
			raw, err := os.ReadFile("schemas/" + tc.tool + ".json")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			err = runCLI("--description", "")
			var refusal ProtocolError
			if decodeErr := json.Unmarshal(stderr.Bytes(), &refusal); err == nil || decodeErr != nil ||
				refusal.Code != "INVALID_PARAMS" || !strings.Contains(refusal.Message, "description") {
				t.Errorf("CLI blank update: error=%v stderr=%s", err, &stderr)
			}
			if after := get(); !reflect.DeepEqual(before, after) {
				t.Fatalf("CLI blank update changed record: %v", after)
			}

			var log bytes.Buffer
			prevLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(prevLogger) })

			const name = "  Updated name  "
			flags := []string{"--clear-fields", string(mustMarshal(t, tc.optional)), "--" + tc.nameKey, name}
			if tc.tool == "tasks" {
				flags = append(flags, "--agent-id", "text-editor")
			}
			if err := runCLI(flags...); err != nil {
				t.Fatal(err)
			}
			after := get()
			if after[tc.nameKey] != name {
				t.Errorf("%s = %q, want %q", tc.nameKey, after[tc.nameKey], name)
			}
			for _, field := range tc.optional {
				if got := after[field]; got != nil && got != "" {
					t.Errorf("get after clear: %s = %q", field, got)
				}
			}
			if tc.tool == "tasks" {
				history := callTextUpdateTool(t, p, tc.tool, map[string]any{"action": "list_status_history", tc.idKey: id})
				if !slices.ContainsFunc(history["history"].([]any), func(raw any) bool {
					row := raw.(map[string]any)
					return row["changed_by"] == "text-editor" && row["old_status"] == before["status"] &&
						row["new_status"] == after["status"] && row["change_reason"] == "Explicitly cleared fields: description, acceptance_criteria"
				}) {
					t.Errorf("missing clear audit: %v", history)
				}
			} else {
				var event struct {
					Message string   `json:"msg"`
					Entity  string   `json:"entity_type"`
					ID      string   `json:"entity_id"`
					Fields  []string `json:"clear_fields"`
				}
				if err := json.Unmarshal(log.Bytes(), &event); err != nil {
					t.Fatalf("read clear log: %v, %s", err, &log)
				}
				if event.Message != "explicit text fields cleared" || event.Entity != strings.TrimSuffix(tc.tool, "s") ||
					event.ID != id || !slices.Equal(event.Fields, tc.optional) {
					t.Errorf("clear log = %s", &log)
				}
			}
		})
	}
}

func TestTaskUpdateTextClearAuditRollback(t *testing.T) {
	for _, status := range []string{"", "cancelled"} {
		t.Run("status="+status, func(t *testing.T) {
			p := testPlugin(t)
			id := seedTextUpdate(t, p, "tasks", "name", []string{"description"})
			get := func() map[string]any {
				return callTextUpdateTool(t, p, "tasks", map[string]any{"action": "get", "task_id": id})
			}
			before := get()
			store := p.Store().(*sqlite.SQLiteStore)
			_, err := store.DB().ExecContext(t.Context(), `CREATE TRIGGER fail_text_clear_history BEFORE INSERT ON task_status_log
				WHEN NEW.reason LIKE 'Explicitly cleared fields:%'
				BEGIN SELECT RAISE(FAIL, 'injected clear history failure'); END`)
			if err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"action": "update", "task_id": id, "clear_fields": []string{"description"}}
			if status != "" {
				args["status"] = status
				args["reason"] = "normal transition reason"
			}
			_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, args))
			var protocolErr *ProtocolError
			if !errors.As(err, &protocolErr) || protocolErr.Code != "INTERNAL" {
				t.Errorf("expected clear audit failure, got %v", err)
			}
			if after := get(); !reflect.DeepEqual(before, after) {
				t.Errorf("clear audit failure changed task: %v", after)
			}
			if _, err := store.DB().ExecContext(t.Context(), "DROP TRIGGER fail_text_clear_history"); err != nil {
				t.Fatal(err)
			}
			callTextUpdateTool(t, p, "tasks", args)
			after := get()
			if after["description"] != "" || (status != "" && after["status"] != status) {
				t.Errorf("retry after removing injected failure did not apply update: %v", after)
			}
		})
	}
}

func seedTextUpdate(t *testing.T, p *Plugin, tool, name string, fields []string) string {
	t.Helper()
	args := map[string]any{"action": "create", name: "Original name"}
	for _, field := range fields {
		args[field] = "Original " + field
	}
	if tool != "projects" {
		project := callTextUpdateTool(t, p, "projects", map[string]any{"action": "create", "name": "Text update project"})
		if tool == "journeys" {
			epic := callTextUpdateTool(t, p, "epics", map[string]any{"action": "create", "name": "Parent epic", "project_id": project["id"]})
			args["epic_id"] = epic["id"]
		} else {
			args["project_id"] = project["id"]
		}
	}
	return callTextUpdateTool(t, p, tool, args)["id"].(string)
}

func callTextUpdateTool(t *testing.T, p *Plugin, tool string, args map[string]any) map[string]any {
	t.Helper()
	raw, err := p.HandleRequest(t.Context(), tool, mustMarshal(t, args))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	return row
}

func requireTextRefusal(t *testing.T, err error, field string) {
	t.Helper()
	var protocolErr *ProtocolError
	if !errors.As(err, &protocolErr) || protocolErr.Code != "INVALID_PARAMS" || !strings.Contains(protocolErr.Message, field) {
		t.Errorf("expected INVALID_PARAMS naming %s, got %v", field, err)
	}
}
