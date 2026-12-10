package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/google/uuid"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin"
	hostplugin "wefthq.dev/weft/internal/plugin"
)

// DefaultToolTimeout is the default timeout for plugin tool invocations.
const DefaultToolTimeout = 30 * time.Second

// PluginProxyTool implements Tool by forwarding invocations to a plugin's
// transport. Core acts as a thin proxy — it builds the gomcp.Tool definition
// from the bundle declaration and routes Handle calls to the plugin.
type PluginProxyTool struct {
	coreOwned       bool
	name            string
	description     string
	schema          map[string]any
	transport       plugin.Transport
	component       string
	timeout         time.Duration
	servingIdentity hostplugin.ServingPluginIdentity

	definitionOnce   sync.Once
	cachedDefinition gomcp.Tool
}

// NewPluginProxyTool creates a proxy tool that forwards to a plugin.
func NewPluginProxyTool(name, description string, schema map[string]any, transport plugin.Transport, component string, timeout time.Duration, options ...PluginProxyOption) *PluginProxyTool {
	if component == "" {
		component = "tools"
	}
	if timeout <= 0 {
		timeout = DefaultToolTimeout
	}
	tool := &PluginProxyTool{
		name:        name,
		description: description,
		schema:      schema,
		transport:   transport,
		component:   component,
		timeout:     timeout,
	}
	for _, option := range options {
		option(tool)
	}
	return tool
}

// Definition returns the MCP tool schema built from the plugin's declaration.
//
// Plugin schemas frequently follow an action-dispatch pattern, declaring only
// the "action" property at the top level and pushing per-action fields into
// oneOf branches for JSON-Schema-aware validation. Most MCP clients (Claude
// Code in particular) only display the top-level Properties map when listing
// tools, so any field hidden inside oneOf becomes invisible to the agent and
// gets stripped from the call. Before handing the schema to mcp-go, flatten
// every oneOf branch's properties into the top-level Properties map.
//
// We emit the schema via RawInputSchema rather than mcp-go's structured
// ToolInputSchema. The structured form only marshals type/properties/required
// and would silently drop metadata such as $schema, $id, and
// additionalProperties; emitting raw JSON keeps that metadata intact on the
// wire. Top-level oneOf/allOf/anyOf are intentionally stripped because
// Anthropic's tool-use API rejects them in input_schema.
func (t *PluginProxyTool) Definition() gomcp.Tool {
	t.definitionOnce.Do(func() {
		flat := FlattenPluginSchema(t.schema)
		description, descriptionErr := PluginToolDescription(t.description, flat)
		if descriptionErr != nil {
			slog.Error("plugin tool description render failed", "tool", t.name, "error", descriptionErr)
			description = t.description + "\n\nSCHEMA RENDER ERROR: " + descriptionErr.Error()
		}
		delete(flat, actionDiscoveryKey)

		// Ensure type defaults to "object" so the emitted schema is always
		// well-formed even when a plugin manifest forgets to declare it.
		if _, ok := flat["type"]; !ok {
			flat["type"] = "object"
		}

		raw, err := json.Marshal(flat)
		if err != nil {
			// Fallback: emit a minimal but valid schema on marshal failure rather
			// than crashing the server during tools/list. mcp-go's structured
			// path is used here because RawInputSchema requires a non-empty
			// payload.
			slog.Warn("plugin tool schema marshal failed, emitting minimal schema",
				"tool", t.name,
				"error", err,
			)
			t.cachedDefinition = gomcp.Tool{
				Name:        t.name,
				Description: description,
				InputSchema: gomcp.ToolInputSchema{
					Type:       "object",
					Properties: map[string]any{},
				},
			}
			return
		}

		t.cachedDefinition = gomcp.Tool{
			Name:           t.name,
			Description:    description,
			RawInputSchema: raw,
		}
	})
	return t.cachedDefinition
}

// FlattenPluginSchema returns a copy of schema with every property declared in
// oneOf/anyOf/allOf fragments promoted into top-level "properties". The original
// schema is not mutated; the action property's enum (when present at the top
// level) is preserved verbatim, and per-branch action const overrides are
// dropped during the merge so the top-level action property keeps its full
// enum. Top-level oneOf/allOf/anyOf are stripped from the emitted schema after
// flattening; nested usages inside property schemas are left untouched.
// A private carrier preserves per-action discovery summaries before stripping;
// Definition removes that carrier before emitting the schema.
//
// Property merge rules:
//   - "action": the top-level declaration (with its enum) wins; per-branch
//     const overrides are skipped.
//   - First occurrence wins for the property's structural attributes (type,
//     description, etc.).
//   - "enum" lists are unioned across branches that declare the same property
//     so callers see every value the field is allowed to take in any action.
//     Without this union, a property whose enum varies across actions (e.g.
//     releases.status only includes "archived" in the list branch) would
//     under- or over-advertise its allowed values depending on iteration
//     order. Conflicts in non-enum attributes log a warning and keep the
//     first-seen value rather than failing the request, so a malformed plugin
//     manifest still produces a usable (if degraded) schema.
func FlattenPluginSchema(schema map[string]any) map[string]any {
	flat := make(map[string]any, len(schema))
	for k, v := range schema {
		flat[k] = v
	}
	discovery := discoverActionInputs(schema)
	if discovery.suffix != "" || discovery.err != nil {
		flat[actionDiscoveryKey] = discovery
	}
	stripTopLevelSchemaCombinators(flat)

	mergedProps := map[string]any{}
	if props, ok := schema["properties"].(map[string]any); ok {
		for name, def := range props {
			if defMap, ok := def.(map[string]any); ok {
				mergedProps[name] = copyPropDef(defMap)
			} else {
				mergedProps[name] = def
			}
		}
	}

	for _, branchMap := range schemaPropertyBranches(schema, 0) {
		branchProps, ok := branchMap["properties"].(map[string]any)
		if !ok {
			continue
		}
		for name, def := range branchProps {
			if name == "action" {
				// Per-branch action overrides are typically a const value
				// that would shadow the top-level enum. Always prefer the
				// top-level declaration so MCP clients see the full enum.
				continue
			}
			defMap, ok := def.(map[string]any)
			if !ok {
				if _, exists := mergedProps[name]; !exists {
					mergedProps[name] = def
				}
				continue
			}
			existing, exists := mergedProps[name]
			if !exists {
				mergedProps[name] = copyPropDef(defMap)
				continue
			}
			existingMap, ok := existing.(map[string]any)
			if !ok {
				continue
			}
			mergePropDef(existingMap, defMap)
		}
	}

	if discovery.err == nil && len(discovery.actions) > 0 {
		action, _ := mergedProps["action"].(map[string]any)
		if action == nil {
			action = map[string]any{"type": "string"}
		}
		_, hasEnum := action["enum"]
		_, hasConst := action["const"]
		if !hasEnum && !hasConst {
			names := make([]any, len(discovery.actions))
			for i, name := range discovery.actions {
				names[i] = name
			}
			action["enum"] = names
		}
		mergedProps["action"] = action
	}

	if len(mergedProps) > 0 {
		flat["properties"] = mergedProps
	}

	return flat
}

// ActionSchemasByName projects flag definitions from the same action views used
// for MCP discovery. The required list is retained for schema consumers, while
// the CLI gets its full presence contract from PluginActionRequirements.
func ActionSchemasByName(schema map[string]any) map[string]map[string]any {
	views, err := pluginActionViews(schema)
	if err != nil || len(views) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(views))
	for _, view := range views {
		scoped := make(map[string]any, len(view.root)+len(view.branch))
		for key, value := range view.root {
			scoped[key] = value
		}
		for key, value := range view.branch {
			scoped[key] = value
		}
		stripTopLevelSchemaCombinators(scoped)
		if required, exists := scoped["required"]; exists {
			scoped["required"] = copyRequiredList(required)
		}
		properties := make(map[string]any)
		projectActionProperties(properties, view.root, 0)
		projectActionProperties(properties, view.branch, 0)
		scoped["properties"] = properties
		out[view.name] = scoped
	}
	return out
}

func projectActionProperties(dst map[string]any, schema map[string]any, depth int) {
	if depth > 32 {
		return
	}
	branches, _ := schema["allOf"].([]any)
	for _, raw := range branches {
		branch, _ := raw.(map[string]any)
		projectActionProperties(dst, branch, depth+1)
	}
	properties, _ := schema["properties"].(map[string]any)
	for name, value := range properties {
		if def, ok := value.(map[string]any); ok {
			dst[name] = copyPropDef(def)
		} else {
			dst[name] = value
		}
	}
}

func flattenPluginSchema(schema map[string]any) map[string]any {
	return FlattenPluginSchema(schema)
}

func stripTopLevelSchemaCombinators(schema map[string]any) {
	delete(schema, "oneOf")
	delete(schema, "allOf")
	delete(schema, "anyOf")
}

// copyPropDef returns a shallow copy of a JSON-Schema property definition so
// the merged schema never aliases into a plugin's source map. Enum slices are
// re-allocated so subsequent unions don't mutate the plugin's data either.
func copyPropDef(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		if k == "enum" {
			if vals, ok := v.([]any); ok {
				dup := make([]any, len(vals))
				copy(dup, vals)
				out[k] = dup
				continue
			}
		}
		out[k] = v
	}
	return out
}

func copyRequiredList(src any) any {
	switch vals := src.(type) {
	case []any:
		dup := make([]any, len(vals))
		copy(dup, vals)
		return dup
	case []string:
		dup := make([]string, len(vals))
		copy(dup, vals)
		return dup
	default:
		return src
	}
}

// mergePropDef merges the next branch's declaration of the same property into
// existing. Enums are unioned (preserving first-seen order); non-enum
// attributes follow first-wins semantics, with a warning logged when later
// branches contradict an earlier one. existing is mutated in place.
func mergePropDef(existing, next map[string]any) {
	for k, v := range next {
		if k == "enum" {
			existing["enum"] = unionEnumValues(existing["enum"], v)
			continue
		}
		prior, hasPrior := existing[k]
		if !hasPrior {
			existing[k] = v
			continue
		}
		if !equalsJSON(prior, v) {
			// Benign first-wins resolution: plugin schemas intentionally
			// reuse property names across oneOf branches with per-branch
			// descriptions. This is a diagnostic, not a warning — log at
			// Debug so it stays out of normal CLI output but remains
			// reachable via WEFT_LOG_LEVEL=DEBUG.
			slog.Debug("plugin schema property declared with conflicting attribute across oneOf branches; keeping first-seen value",
				"attribute", k,
				"first", prior,
				"next", v,
			)
		}
	}
}

// unionEnumValues merges two enum slices preserving first-seen ordering. If
// either side is not a slice, the slice side wins; if neither is a slice,
// the next value wins (callers ensure existing is non-nil when reachable).
func unionEnumValues(existing, next any) []any {
	out := []any{}
	seen := map[string]bool{}
	add := func(vals []any) {
		for _, v := range vals {
			key := enumKey(v)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, v)
		}
	}
	if existingSlice, ok := existing.([]any); ok {
		add(existingSlice)
	}
	if nextSlice, ok := next.([]any); ok {
		add(nextSlice)
	}
	if len(out) == 0 {
		// Neither side was a slice; preserve whichever was non-nil (next wins
		// if both are non-nil non-slice values, matching first-wins for
		// structural attributes).
		if existing != nil {
			return []any{existing}
		}
		if next != nil {
			return []any{next}
		}
	}
	return out
}

// enumKey builds a stable string key for an enum value so the union dedupes
// strings, numbers, and bools without false collisions. Non-primitive values
// fall back to their fmt-rendered form, which is sufficient for JSON Schema
// enum entries (always primitives in practice).
func enumKey(v any) string {
	switch x := v.(type) {
	case string:
		return "s:" + x
	case bool:
		if x {
			return "b:true"
		}
		return "b:false"
	default:
		return fmt.Sprintf("v:%v", v)
	}
}

// equalsJSON compares two values for structural equality with primitive
// fast-paths and a reflect.DeepEqual fallback for nested schema fragments.
func equalsJSON(a, b any) bool {
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case float64:
		bv, ok := b.(float64)
		return ok && av == bv
	case nil:
		return b == nil
	}
	return reflect.DeepEqual(a, b)
}

// Handle forwards the tool invocation to the plugin via its transport.
func (t *PluginProxyTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (result *gomcp.CallToolResult, resultErr error) {
	defer func() { result = stampServingPluginIdentity(result, t.servingIdentity) }()
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	t.restoreExactIntegerArguments(ctx, req.Params.Arguments)
	if err := hostplugin.RefuseUnknownToolArguments(t.schema, req.Params.Arguments); err != nil {
		return protocolErrorResult("INVALID_PARAMS", err.Error(), nil), nil
	}

	// Build the plugin request: forward tool arguments.
	params := map[string]any{
		"tool":      t.name,
		"arguments": req.Params.Arguments,
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		message := fmt.Sprintf("failed to marshal tool params: %v", err)
		return protocolErrorResult("INTERNAL_ERROR", message, map[string]any{
			"next_action": "report this: the tool arguments could not be encoded for the plugin",
		}), nil
	}

	pluginReq := &plugin.Request{
		Type:      "request",
		Component: t.component,
		Method:    "handle",
		Params:    paramsJSON,
		RequestID: uuid.NewString(),
	}

	if t.transport == nil {
		return protocolErrorResult("PROVIDER_UNAVAILABLE", fmt.Sprintf("plugin tool %q unavailable: no transport", t.name), nil), nil
	}
	resp, err := t.transport.Send(ctx, pluginReq)
	if err != nil {
		var protocolErr *plugin.ProtocolError
		if errors.As(err, &protocolErr) && protocolErr != nil {
			return protocolErrorResult(protocolErr.Code, protocolErr.Message, protocolErr.Details), nil
		}
		if ctx.Err() == context.DeadlineExceeded {
			message := fmt.Sprintf("plugin tool %q timed out after %s", t.name, t.timeout)
			return protocolErrorResult("TIMEOUT", message, map[string]any{
				"next_action": "retry when the owning plugin is responsive",
			}), nil
		}
		message := fmt.Sprintf("plugin tool %q unavailable: %v", t.name, err)
		return protocolErrorResult("PROVIDER_UNAVAILABLE", message, map[string]any{
			"next_action": "check that the owning plugin is active and retry",
		}), nil
	}

	if resp == nil {
		return protocolErrorResult("PROVIDER_UNAVAILABLE", fmt.Sprintf("plugin tool %q unavailable: empty response", t.name), nil), nil
	}

	// Check for protocol error.
	if resp.Error != nil {
		slog.Debug("plugin tool returned error",
			"tool", t.name,
			"code", resp.Error.Code,
			"message", resp.Error.Message)
		return protocolErrorResult(resp.Error.Code, resp.Error.Message, resp.Error.Details), nil
	}

	if control, ok := plugin.DecodeCLIControl(resp.Result); ok {
		return pluginCLIControlResult(control), nil
	}

	// Return the plugin's result as text content.
	// The plugin controls the response format — core doesn't interpret it.
	return gomcp.NewToolResultText(string(resp.Result)), nil
}

func pluginCLIControlResult(control plugin.CLIControl) *gomcp.CallToolResult {
	if control.ExitCode == 0 {
		result := gomcp.NewToolResultText(control.Stdout)
		if control.Stderr != "" {
			result.Content = append(result.Content, gomcp.TextContent{Type: "text", Text: control.Stderr})
		}
		return result
	}

	details := map[string]any{"exit_code": control.ExitCode}
	if control.Stdout != "" {
		var structured any
		if err := json.Unmarshal([]byte(control.Stdout), &structured); err == nil {
			details["result"] = structured
		} else {
			details["stdout"] = control.Stdout
		}
	}
	if control.Stderr != "" {
		details["stderr"] = control.Stderr
	}
	message := control.Error
	if message == "" {
		message = "plugin command reported failure"
	}
	return protocolErrorResult("PLUGIN_EXIT", message, details)
}

func protocolErrorResult(code, message string, details map[string]any) *gomcp.CallToolResult {
	envelope := plugin.ProtocolError{
		Code:    code,
		Message: message,
	}
	if len(details) > 0 {
		envelope.Details = details
	}

	rendered, err := json.Marshal(envelope)
	if err != nil {
		return gomcp.NewToolResultError(message)
	}
	return gomcp.NewToolResultError(string(rendered))
}
