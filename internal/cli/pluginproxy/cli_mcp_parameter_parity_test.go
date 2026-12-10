// Parameter parity between the two surfaces a plugin tool is callable from.
//
// A plugin declares one JSON Schema per tool. Two consumers read it:
//
//	MCP  — publishes the flattened schema; every declared property is callable.
//	CLI  — `internal/cli/pluginproxy` turns an ACTION-SCOPED view of the same
//	       schema into cobra flags.
//
// When those two views disagree, a parameter exists on the tool and is
// reachable from only one of them. That has shipped twice, both times on the
// deploy path, and both times the symptom was the same: the surface an
// operator was *required* to use could not express the argument the gate
// demanded. The second occurrence is the reason this file exists.
//
// The guard below fails on any property the MCP surface declares for an action
// that the generated CLI cannot route to, and on any CLI flag that routes to a
// property the action does not declare. Divergences that are correct by design
// are listed in parameterParityAllowlist WITH A REASON — an unexplained entry
// is not allowed, because the value of this guard is entirely in the fact that
// somebody had to write down why.
//
// SCOPE, STATED HONESTLY: this test reads the schemas shipped IN THIS REPO
// (the bundled weft-local plugin). It cannot see an out-of-repo plugin's
// schemas, so it proves parity for what weft ships, not for whatever plugin is
// installed on a given machine. The surface that makes an installed plugin's
// divergence visible at runtime is `weft __complete <tool> <action> --`, which
// resolves the live command tree; the separate registration-parity test
// asserts that tree is built from the active plugin selection rather than the
// bundled fallback.
package pluginproxy

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/mcp"
)

// parityException explains one accepted difference between the MCP-declared
// parameters of a tool action and the parameters the generated CLI can route.
type parityException struct {
	// Property is the MCP-declared property path (dotted for nested keys).
	Property string
	// Reason must say why the difference is correct. The test refuses a blank.
	Reason string
}

// parameterParityAllowlist maps "<tool> <action>" to the accepted differences
// for that action. Keep it small: every entry is a parameter an operator can
// reach from one surface and not the other.
var parameterParityAllowlist = map[string][]parityException{
	// `tasks update` declares each mutable field TWICE: once flat at the top
	// level and once inside the `update_fields` object. The handler accepts
	// both — see updateTaskParams in plugins/weft-local/handlers_core.go,
	// which carries both the flat pointers and *singleTaskUpdateInput. The
	// proxy's nested-flag routing deliberately normalizes `--description` and
	// friends onto the nested form, so the flat duplicate is MCP-reachable and
	// CLI-unreachable BY THE SAME KEY. No parameter is lost: every one of
	// these is settable from the CLI as `update_fields.<name>`, which is the
	// form the handler prefers.
	//
	// This is the one shape this guard tolerates: a property whose VALUE is
	// still reachable from the CLI under a different declared path. A property
	// reachable from neither path is the defect the guard exists to catch.
	"tasks update": {
		{Property: "acceptance_criteria", Reason: "flat alias of update_fields.acceptance_criteria; CLI routes the nested form, handler accepts both"},
		{Property: "assigned_agent", Reason: "flat alias of update_fields.assigned_agent; CLI routes the nested form, handler accepts both"},
		{Property: "description", Reason: "flat alias of update_fields.description; CLI routes the nested form, handler accepts both"},
		{Property: "estimated_hours", Reason: "flat alias of update_fields.estimated_hours; CLI routes the nested form, handler accepts both"},
		{Property: "needs_design", Reason: "flat alias of update_fields.needs_design; CLI routes the nested form, handler accepts both"},
		{Property: "priority", Reason: "flat alias of update_fields.priority; CLI routes the nested form, handler accepts both"},
		{Property: "release_id", Reason: "flat alias of update_fields.release_id; CLI routes the nested form, handler accepts both"},
		{Property: "status", Reason: "flat alias of update_fields.status; CLI routes the nested form, handler accepts both"},
		{Property: "name", Reason: "flat alias of update_fields.name; CLI routes the nested form, handler accepts both"},
		{Property: "wsjf_user_value", Reason: "flat alias of update_fields.wsjf_user_value; CLI routes the nested form, handler accepts both"},
		{Property: "wsjf_time_criticality", Reason: "flat alias of update_fields.wsjf_time_criticality; CLI routes the nested form, handler accepts both"},
		{Property: "wsjf_risk_reduction", Reason: "flat alias of update_fields.wsjf_risk_reduction; CLI routes the nested form, handler accepts both"},
		{Property: "wsjf_job_size", Reason: "flat alias of update_fields.wsjf_job_size; CLI routes the nested form, handler accepts both"},
	},
}

// TestCLIMCPParameterParity compares, per tool and per action, the parameters
// the CLI can route against the parameters the MCP schema declares.
func TestCLIMCPParameterParity(t *testing.T) {
	for key, exceptions := range parameterParityAllowlist {
		for _, e := range exceptions {
			if strings.TrimSpace(e.Reason) == "" {
				t.Fatalf("allowlist entry %q / %q has no reason; an unexplained exception defeats the guard", key, e.Property)
			}
		}
	}

	schemaDir := filepath.Join(weftLocalPluginDir(), "schemas")
	entries, err := os.ReadDir(schemaDir)
	if err != nil {
		t.Fatalf("read schema dir %s: %v", schemaDir, err)
	}

	var tools []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		tools = append(tools, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(tools)
	// Guard the guard: an empty or near-empty tool list would make this test
	// pass while measuring nothing. The bundled plugin ships well over five
	// tool schemas; assert a floor rather than an exact count so adding a tool
	// does not fail an unrelated build.
	if len(tools) < 5 {
		t.Fatalf("found %d tool schemas under %s; the sweep is degenerate", len(tools), schemaDir)
	}

	var divergences []string
	checkedActions := 0
	for _, tool := range tools {
		raw := loadWeftLocalToolSchema(t, tool)
		actionSchemas := mcp.ActionSchemasByName(raw)
		if actionSchemas == nil {
			// A bare (actionless) tool: compare against the flattened schema.
			actionSchemas = map[string]map[string]any{"": mcp.FlattenPluginSchema(raw)}
		}
		actions := make([]string, 0, len(actionSchemas))
		for action := range actionSchemas {
			actions = append(actions, action)
		}
		sort.Strings(actions)

		for _, action := range actions {
			checkedActions++
			schema := actionSchemas[action]
			key := strings.TrimSpace(tool + " " + action)

			declared := declaredParameterPaths(schema)
			routable := routableParameterPaths(schema)

			allowed := map[string]bool{}
			for _, e := range parameterParityAllowlist[key] {
				allowed[e.Property] = true
			}

			for _, property := range sortedKeys(declared) {
				if routable[property] || allowed[property] {
					continue
				}
				divergences = append(divergences, fmt.Sprintf(
					"%s: MCP declares %q but the CLI cannot route it", key, property))
			}
			for _, property := range sortedKeys(routable) {
				if declared[property] || allowed[property] {
					continue
				}
				divergences = append(divergences, fmt.Sprintf(
					"%s: the CLI routes %q but the action does not declare it", key, property))
			}
		}
	}

	if checkedActions == 0 {
		t.Fatal("compared zero tool actions; the sweep is degenerate")
	}
	t.Logf("compared %d tool/action pairs across %d tools", checkedActions, len(tools))

	if len(divergences) > 0 {
		sort.Strings(divergences)
		t.Fatalf("CLI and MCP parameter surfaces diverge (%d):\n  %s\n\n"+
			"Either declare the property in the action branch the CLI builds flags from, or add it to "+
			"parameterParityAllowlist with a reason.",
			len(divergences), strings.Join(divergences, "\n  "))
	}
}

// declaredParameterPaths returns the wire parameter paths an MCP caller may
// send for one action schema. Object properties that themselves declare
// properties contribute their nested keys as dotted paths, because that is the
// granularity the CLI routes at (a nested flag sets one key inside the object).
// The object itself is also a valid wire key, so it is included too.
func declaredParameterPaths(schema map[string]any) map[string]bool {
	out := map[string]bool{}
	for name, raw := range schemaProperties(schema) {
		if name == "action" {
			continue
		}
		out[name] = true
		def, _ := raw.(map[string]any)
		nested, ok := def["properties"].(map[string]any)
		if !ok {
			continue
		}
		for nestedName := range nested {
			out[name+"."+nestedName] = true
		}
	}
	return out
}

// routableParameterPaths returns the wire parameter paths the generated CLI
// can actually produce for one action, derived from the same binding table the
// dispatch path uses rather than from flag names — an alias and its canonical
// property must count as the one property they both set.
func routableParameterPaths(actionSchema map[string]any) map[string]bool {
	cmd := &cobra.Command{Use: "probe", SilenceUsage: true, SilenceErrors: true}
	bindings := bindSchemaFlags(cmd, actionSchema)
	props := schemaProperties(actionSchema)
	out := map[string]bool{}
	for _, binding := range bindings {
		if binding.kind == flagRawJSON {
			// The shared `--json` catch-all can carry any key. Counting it as
			// a route for every property would make this guard vacuous, so it
			// is deliberately not credited.
			continue
		}
		if binding.nestUnder != "" {
			out[binding.nestUnder] = true
			out[binding.nestUnder+"."+binding.property] = true
			continue
		}
		out[binding.property] = true
		if binding.kind == flagComplexJSON {
			// A per-property object flag (e.g. `--update-fields '{...}'`)
			// carries the whole object, so every key that object declares is
			// reachable through it. This is a route, not an escape hatch: the
			// key lands under a named property the action declares.
			def, _ := props[binding.property].(map[string]any)
			nested, _ := def["properties"].(map[string]any)
			for nestedName := range nested {
				out[binding.property+"."+nestedName] = true
			}
		}
	}
	return out
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
