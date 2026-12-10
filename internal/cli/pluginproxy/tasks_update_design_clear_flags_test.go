// Regression coverage for the audited needs_design clear surface on the
// generated `weft tasks update` CLI, and the backward-compatibility pin for
// requests that omit the newly published fields.
//
// This is the sibling of releases_update_bypass_flags_test.go: there, the
// handler accepted release-bypass wire params the published schema omitted; here
// the handler accepts agent_id, reason and the design_cleared pair that the
// tasks schema omitted, so the schema-built CLI had no flags for them and the
// audited needs_design clear on a status change was reachable only via
// hand-built JSON.
package pluginproxy

import (
	"testing"
	"time"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
)

// runTasksUpdate executes `tasks update` and returns the arguments the proxy
// routed to the plugin.
func runTasksUpdate(t *testing.T, args ...string) map[string]any {
	t.Helper()
	return runWeftLocalUpdate(t, "tasks", args...)
}

// TestTasksUpdate_RegistersDesignClearFlags asserts the generated update
// subcommand exposes the audited-clear and transition-actor flags. A want-list
// only proves what it names is present, so these four flags are enumerated and
// each is required to be a string kind.
func TestTasksUpdate_RegistersDesignClearFlags(t *testing.T) {
	rawSchema := loadWeftLocalToolSchema(t, "tasks")
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{{
		Name:          "tasks",
		Description:   "Tasks fixture",
		Schema:        mcp.FlattenPluginSchema(rawSchema),
		ActionSchemas: mcp.ActionSchemasByName(rawSchema),
		Component:     "tools",
		Timeout:       time.Second,
		OwnerPlugin:   "weft-local",
		Transport:     &fakeTransport{},
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	tasks := childByName(root, "tasks")
	if tasks == nil {
		t.Fatal("missing tasks command")
	}
	update := childByName(tasks, "update")
	if update == nil {
		t.Fatal("missing tasks update subcommand")
	}
	for _, name := range []string{"agent-id", "reason", "design-cleared-by", "design-cleared-reason"} {
		flag := update.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("tasks update missing --%s flag", name)
		}
		if flag.Value.Type() != "string" {
			t.Fatalf("--%s flag kind = %s, want string", name, flag.Value.Type())
		}
	}
}

// TestTasksUpdate_RoutesDesignClearParamsFlat asserts the four fields route as
// flat top-level params — not nested in update_fields — because the update
// handler reads them off the top-level updateTaskParams (agent_id -> ChangedBy,
// reason -> transition reason, the pair -> TaskDesignClear).
func TestTasksUpdate_RoutesDesignClearParamsFlat(t *testing.T) {
	captured := runTasksUpdate(t,
		"--id", "T",
		"--status", "todo",
		"--agent-id", "operator-1",
		"--reason", "waiting on upstream dependency",
		"--design-cleared-by", "operator-1",
		"--design-cleared-reason", "spike only, no design needed",
	)

	// --id is the CLI alias for the canonical --task-id.
	if got := captured["task_id"]; got != "T" {
		t.Fatalf("task_id = %v, want T; captured=%#v", got, captured)
	}
	// --status is an update value, so the proxy nests it under update_fields.
	if uf, ok := captured["update_fields"].(map[string]any); ok {
		if got := uf["status"]; got != "todo" {
			t.Fatalf("update_fields.status = %v, want todo; captured=%#v", got, captured)
		}
	} else if got := captured["status"]; got != "todo" {
		t.Fatalf("status = %v, want todo; captured=%#v", got, captured)
	}
	for key, want := range map[string]any{
		"agent_id":              "operator-1",
		"reason":                "waiting on upstream dependency",
		"design_cleared_by":     "operator-1",
		"design_cleared_reason": "spike only, no design needed",
	} {
		if got := captured[key]; got != want {
			t.Errorf("%s = %v, want %v; captured=%#v", key, got, want, captured)
		}
	}
	if uf, ok := captured["update_fields"].(map[string]any); ok {
		for _, key := range []string{"agent_id", "reason", "design_cleared_by", "design_cleared_reason"} {
			if _, nested := uf[key]; nested {
				t.Fatalf("%s must route flat, not under update_fields: %#v", key, captured)
			}
		}
	}
}

// TestTasksUpdate_OmittingNewFieldsUnchanged pins backward compatibility: a
// request that supplies none of the four fields routes exactly as before the
// schema published them — no stray keys appear, and the pre-existing nested
// update_fields path (--name -> update_fields.name) still works.
func TestTasksUpdate_OmittingNewFieldsUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		wantAbsent  []string
		wantPresent map[string]any
	}{
		{
			name:        "bare status update",
			args:        []string{"--id", "T", "--status", "todo"},
			wantAbsent:  []string{"agent_id", "reason", "design_cleared_by", "design_cleared_reason"},
			wantPresent: map[string]any{"task_id": "T"},
		},
		{
			name:        "nested update_fields still nests",
			args:        []string{"--id", "T", "--name", "New title"},
			wantAbsent:  []string{"agent_id", "reason", "design_cleared_by", "design_cleared_reason", "name"},
			wantPresent: map[string]any{"task_id": "T"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured := runTasksUpdate(t, tc.args...)
			for _, key := range tc.wantAbsent {
				if _, ok := captured[key]; ok {
					t.Errorf("%s unexpectedly present; captured=%#v", key, captured)
				}
			}
			for key, want := range tc.wantPresent {
				if got := captured[key]; got != want {
					t.Errorf("%s = %v, want %v; captured=%#v", key, got, want, captured)
				}
			}
			uf, ok := captured["update_fields"].(map[string]any)
			if !ok {
				t.Fatalf("update_fields missing or wrong type: %#v", captured)
			}
			switch tc.name {
			case "bare status update":
				if got := uf["status"]; got != "todo" {
					t.Fatalf("update_fields.status = %v, want todo; captured=%#v", got, captured)
				}
			case "nested update_fields still nests":
				if got := uf["name"]; got != "New title" {
					t.Fatalf("update_fields.name = %v, want New title; captured=%#v", got, captured)
				}
			}
		})
	}
}
