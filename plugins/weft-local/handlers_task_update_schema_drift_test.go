package weftlocal

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// TestTaskUpdateSchemaMatchesHandlerParams closes the drift class where the
// typed `tasks.update` request accepted wire keys that the published schema
// never advertised (agent_id, reason, design_cleared_by, design_cleared_reason
// — the audited needs_design clear on a status change was reachable only by
// hand-built JSON).
//
// Both sides are derived, never hand-listed: the handler side by reflecting
// over updateTaskParams' json tags, the schema side by reading the generated
// schemas/tasks.json the plugin serves. A future field added to one side but
// not the other fails here by name.
//
// A struct field that is a routing/alias concern rather than a published
// property is excluded explicitly, each with its reason.
func TestTaskUpdateSchemaMatchesHandlerParams(t *testing.T) {
	handlerFields := map[string]bool{}
	for _, field := range reflect.VisibleFields(reflect.TypeOf(updateTaskParams{})) {
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		handlerFields[name] = true
	}

	schemaFields := taskUpdateSchemaProperties(t)

	// Excluded from BOTH comparisons. Each is a dispatch/alias concern, not a
	// published property.
	excluded := map[string]string{
		// action: the MCP dispatcher argument, not a task field; the schema
		// declares it as the const discriminator on every oneOf branch.
		"action": "dispatcher argument (schema declares it as the const discriminator)",
		// id: legacy decode-only alias for task_id, coalesced by coalesceID in
		// the update registration; the schema publishes only task_id.
		"id": "legacy CLI alias for task_id, coalesced by coalesceID; not a published property",
	}

	var drift []string
	for name := range handlerFields {
		if _, ok := excluded[name]; ok {
			continue
		}
		if !schemaFields[name] {
			drift = append(drift, fmt.Sprintf("updateTaskParams json tag %q has no matching property in the update schema", name))
		}
	}
	for name := range schemaFields {
		if _, ok := excluded[name]; ok {
			continue
		}
		if !handlerFields[name] {
			drift = append(drift, fmt.Sprintf("update schema property %q has no matching json tag on updateTaskParams", name))
		}
	}
	if len(drift) > 0 {
		sort.Strings(drift)
		t.Fatalf("tasks.update handler/schema drift:\n  - %s", strings.Join(drift, "\n  - "))
	}
}

// taskUpdateSchemaProperties returns the property name set of the update entry
// in the generated tasks schema the plugin serves.
func taskUpdateSchemaProperties(t *testing.T) map[string]bool {
	t.Helper()
	data, err := schemas.Read("tasks")
	if err != nil {
		t.Fatalf("read tasks schema: %v", err)
	}
	var doc struct {
		OneOf []struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse tasks schema: %v", err)
	}
	for _, entry := range doc.OneOf {
		raw, ok := entry.Properties["action"]
		if !ok {
			continue
		}
		var action struct {
			Const string `json:"const"`
		}
		if err := json.Unmarshal(raw, &action); err != nil {
			t.Fatalf("parse action discriminator: %v", err)
		}
		if action.Const != "update" {
			continue
		}
		out := make(map[string]bool, len(entry.Properties))
		for name := range entry.Properties {
			out[name] = true
		}
		return out
	}
	t.Fatal("no update action found in the tasks schema")
	return nil
}
