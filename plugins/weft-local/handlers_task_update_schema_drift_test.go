package weftlocal

import (
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// taskSchemaDriftExclusion names one handler-read path that is intentionally
// absent from the published schema branch (or vice versa). Exclusions are
// exact and carry a reason; anything not listed must agree in both directions.
type taskSchemaDriftExclusion struct {
	action string // empty applies to every action
	path   string // leaf path in the schema / consumed map
	prefix bool   // path is a prefix (for an excluded nested object)
	reason string
}

// taskSchemaDriftExclusions is the one table of intentional handler/schema
// asymmetries for the tasks tool. Each entry is a dispatch/routing alias or an
// internal, host-owned field, never a hidden public parameter.
var taskSchemaDriftExclusions = []taskSchemaDriftExclusion{
	{
		path:   "action",
		reason: "dispatcher argument declared as the const discriminator on every oneOf branch",
	},
	{
		path:   "id",
		reason: "legacy CLI alias coalesced to task_id/dependency_id/escalation_id; the schema publishes the canonical key",
	},
	{
		path:   "filter.",
		prefix: true,
		action: "list",
		reason: "legacy nested filter object accepted alongside the advertised flat list filters",
	},
	{
		path:   "filter.ids",
		action: "batch",
		reason: "internal row selector populated by the batch runner; callers must leave it empty",
	},
	{
		path:   "update.",
		prefix: true,
		action: "batch",
		reason: "legacy alias for update_fields; both spellings are accepted by the handler",
	},
	{
		path:   "update_fields.description",
		action: "batch",
		reason: "single-task-only field consumed by the batch adapter solely to reject it explicitly",
	},
	{
		path:   "update_fields.acceptance_criteria",
		action: "batch",
		reason: "single-task-only field consumed by the batch adapter solely to reject it explicitly",
	},
	{
		path:   "_worker_lanes.",
		prefix: true,
		reason: "host-injected internal lane snapshot declared through x-weft-injected-inputs metadata",
	},
}

// TestTasksSchemaMatchesHandlerParams closes the drift class where a tasks
// action's handler reads a wire key that its published schema branch never
// advertised, or where the schema advertises a key the handler does not read.
// The original tasks.update defect hid four fields (agent_id, reason,
// design_cleared_by, design_cleared_reason) from the schema-built CLI and from
// schema-validating MCP clients; this widens the same guard to every action.
//
// Both sides are derived, never hand-listed: the action set and schema paths
// come from the generated schemas/tasks.json the plugin serves, and the
// handler-read paths come from paramcontract.Analyze over the registered
// handlers. Each schema branch is paired with the params struct its handler
// decodes (recorded by registerHandler); an action with no paired struct fails
// rather than silently dropping out of the sweep.
func TestTasksSchemaMatchesHandlerParams(t *testing.T) {
	data, err := schemas.Read("tasks")
	if err != nil {
		t.Fatalf("read tasks schema: %v", err)
	}
	actions, err := paramcontract.Actions("tasks", data)
	if err != nil {
		t.Fatalf("parse tasks schema: %v", err)
	}
	types := RegisteredParameterTypes()
	used, err := paramcontract.Analyze(".", types)
	if err != nil {
		t.Fatalf("analyze handler reads: %v", err)
	}

	names := make([]string, 0, len(actions))
	for action := range actions {
		names = append(names, action)
	}
	sort.Strings(names)
	if len(names) == 0 {
		t.Fatal("tasks schema advertises no actions; guard would be vacuous")
	}

	for _, action := range names {
		action := action
		t.Run(action, func(t *testing.T) {
			typ, ok := types["tasks."+action]
			if !ok || typ == nil {
				t.Fatalf("tasks %q has no registered params struct to pair with its schema branch", action)
			}
			handlerFields, ok := used["tasks."+action]
			if !ok {
				t.Fatalf("tasks %q has no recorded handler consumption for its paired params struct %s", action, typ)
			}
			schemaFields := make(map[string]bool)
			for _, path := range paramcontract.Paths(actions[action]) {
				schemaFields[path] = true
			}
			if drift := taskHandlerSchemaDrift(action, schemaFields, handlerFields, taskSchemaDriftExclusions); len(drift) > 0 {
				t.Fatalf("tasks.%s handler/schema drift:\n  - %s", action, strings.Join(drift, "\n  - "))
			}
		})
	}
}

// taskHandlerSchemaDrift returns the sorted disagreements between a schema
// branch's advertised leaf paths and the paths its handler reads. It is shared
// by the real-schema sweep above and the two-way mutation proof below.
func taskHandlerSchemaDrift(action string, schemaFields, handlerFields map[string]bool, exclusions []taskSchemaDriftExclusion) []string {
	excluded := func(path string) bool {
		for _, ex := range exclusions {
			if ex.action != "" && ex.action != action {
				continue
			}
			if path == ex.path {
				return true
			}
			if ex.prefix && strings.HasPrefix(path, ex.path) {
				return true
			}
		}
		return false
	}
	var drift []string
	for path := range handlerFields {
		if excluded(path) {
			continue
		}
		if !schemaFields[path] {
			drift = append(drift, "handler-read field "+quotePath(path)+" has no matching property in the "+action+" schema branch")
		}
	}
	for path := range schemaFields {
		if excluded(path) {
			continue
		}
		if !handlerFields[path] {
			drift = append(drift, action+" schema property "+quotePath(path)+" is not read by the handler")
		}
	}
	sort.Strings(drift)
	return drift
}

func quotePath(path string) string {
	return `"` + path + `"`
}

// TestTaskHandlerSchemaDriftDetectsBothDirections proves the shared helper is
// not a one-way sweep: a handler-read field absent from the schema and a schema
// field nobody reads each produce a named finding.
func TestTaskHandlerSchemaDriftDetectsBothDirections(t *testing.T) {
	for _, tc := range []struct {
		name          string
		schemaFields  map[string]bool
		handlerFields map[string]bool
		want          string
	}{
		{
			name:          "handler-read field missing from schema",
			schemaFields:  map[string]bool{"action": true, "task_id": true},
			handlerFields: map[string]bool{"action": true, "task_id": true, "agent_name": true},
			want:          `handler-read field "agent_name" has no matching property`,
		},
		{
			name:          "schema field not read by handler",
			schemaFields:  map[string]bool{"action": true, "task_id": true, "phantom": true},
			handlerFields: map[string]bool{"action": true, "task_id": true},
			want:          `schema property "phantom" is not read by the handler`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drift := taskHandlerSchemaDrift("probe", tc.schemaFields, tc.handlerFields, taskSchemaDriftExclusions)
			if len(drift) != 1 || !strings.Contains(drift[0], tc.want) {
				t.Fatalf("drift = %v, want one finding containing %q", drift, tc.want)
			}
		})
	}
}
