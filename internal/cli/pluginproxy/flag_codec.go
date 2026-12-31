package pluginproxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"wefthq.dev/weft/internal/plugin"
)

type flagKind string

const (
	flagString  flagKind = "string"
	flagBool    flagKind = "boolean"
	flagInt     flagKind = "integer"
	flagFloat   flagKind = "number"
	flagRawJSON flagKind = "json"
	// flagComplexJSON is a per-property flag (e.g. --metadata='{...}')
	// generated for a JSON-Schema type:object / type:array property so
	// each complex field is independently discoverable in --help. Its
	// value is parsed as JSON and bound to the property by name, unlike
	// flagRawJSON which is the shared --json catch-all merged across all
	// keys. Per-property flags supplement (do not replace) --json.
	flagComplexJSON flagKind = "complex-json"
)

type flagBinding struct {
	property  string
	name      string
	kind      flagKind
	nestUnder string
	schema    map[string]any
	aliases   []string
}

func bindSchemaFlags(cmd *cobra.Command, flagSchema map[string]any) []flagBinding {
	props := schemaProperties(flagSchema)
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)

	var bindings []flagBinding
	needsRawJSON := false
	used := map[string]bool{}
	reservedFlags := map[string]bool{"json": true, plugin.ListOutputFormatFlag: true}
	for _, property := range names {
		if property == "action" {
			continue
		}
		// Reserve the kebab name of EVERY non-action property — including
		// complex (object/array) properties, which now create their own
		// per-property flag (--metadata) and must not be shadowed by an
		// alias normalizing onto them.
		if flagName := plugin.ToolCLIFlagName(property); flagName != "" {
			reservedFlags[flagName] = true
		}
	}
	nestTargets := nestedFlagTargets(props)
	aliases := map[string]string{}
	for _, property := range names {
		if property == "action" {
			continue
		}
		def, _ := props[property].(map[string]any)
		kind := kindForProperty(def)
		if kind == flagRawJSON {
			// Always keep the shared --json catch-all reachable for
			// callers that template the whole argument blob.
			needsRawJSON = true
		}
		flagName := plugin.ToolCLIFlagName(property)
		// Admission rejects the reserved selector. Keep it safe for
		// callers that supply a command schema directly, too.
		if flagName == "" || flagName == "json" || flagName == plugin.ListOutputFormatFlag {
			continue
		}
		if used[flagName] {
			slog.Warn("pluginproxy: kebab-case flag-name collision; later property ignored",
				"flag", flagName,
				"property", property,
				"command", cmd.Name())
			continue
		}
		used[flagName] = true
		if kind == flagRawJSON {
			// A per-property flag also makes each complex input
			// independently discoverable in --help.
			cmd.Flags().String(flagName, "", complexPropertyUsage(def))
			bindings = append(bindings, flagBinding{property: property, name: flagName, kind: flagComplexJSON, nestUnder: nestTargets[property], schema: def})
			continue
		}
		var boundAliases []string
		for _, alias := range cliAliases(def) {
			aliasName := plugin.ToolCLIFlagName(alias)
			if aliasName == "" || reservedFlags[aliasName] {
				continue
			}
			if _, exists := aliases[aliasName]; exists {
				continue
			}
			aliases[aliasName] = flagName
			boundAliases = append(boundAliases, aliasName)
		}
		usage := propertyUsage(def)
		if _, union := def["type"].([]any); union {
			// Keep the named flag textual. The JSON flag carries other
			// types without reinterpreting an existing string argument.
			needsRawJSON = true
			usage = strings.TrimSpace(usage + " (use --json for non-string values)")
		}
		switch kind {
		case flagBool:
			cmd.Flags().Bool(flagName, false, usage)
		case flagInt:
			cmd.Flags().Int(flagName, 0, usage)
		case flagFloat:
			cmd.Flags().Float64(flagName, 0, usage)
		default:
			cmd.Flags().String(flagName, "", usage)
		}
		bindings = append(bindings, flagBinding{property: property, name: flagName, kind: kind, nestUnder: nestTargets[property], aliases: boundAliases})
	}
	registerFlagAliases(cmd, aliases)
	if needsRawJSON && !used["json"] {
		cmd.Flags().String("json", "", "JSON object with additional arguments")
		bindings = append(bindings, flagBinding{name: "json", kind: flagRawJSON, schema: flagSchema})
	}
	return bindings
}

type collectedInputs struct {
	arguments map[string]any
	sources   map[string]string
}

// collectArguments materializes the arguments map dispatched to the
// plugin from the cobra-parsed flag set.
//
// Precedence rules:
//
//   - Explicit typed flags (--foo, --count, --enabled, …) ALWAYS win
//     over keys nested inside --json. The previous implementation
//     merged --json LAST and silently clobbered any explicit value
//     shared with the JSON blob, which made `--id A --json '{"id":"B"}'`
//     send B to the plugin — a footgun for scripts that templated
//     --json from one source and overrode a single field on the CLI.
//   - --json contributes only the keys not already set by explicit
//     flags. Keys present only in --json pass through unchanged.
//   - The synthesized "action" key (from the cobra subcommand name)
//     is set first and is treated like an explicit flag; --json
//     cannot override it.
func collectArguments(cmd *cobra.Command, bindings []flagBinding, action string) (collectedInputs, error) {
	out := map[string]any{}
	sources := map[string]string{}
	explicitNested := map[string]map[string]bool{}
	// origins records which explicit flag last supplied a property path so a
	// second explicit flag setting the same path can be checked for a
	// conflict instead of silently overwriting the first value.
	origins := map[string]string{}
	// explicitTopLevel records top-level keys set wholesale by an
	// explicit flag whose value is itself a JSON object (a
	// flagComplexJSON property like --metadata). Without it the later
	// --json merge would call mergeNestedJSON into the explicit map and
	// silently fill in keys from --json, defeating the precedence rule
	// that an explicit --flag wins over --json.
	explicitTopLevel := map[string]bool{}
	if action != "" {
		out["action"] = action
		sources["action"] = "action selector"
	}

	// Stash --json contents until AFTER explicit flag bindings have been
	// applied. Defer the actual merge so explicit values win.
	var jsonExtras map[string]any
	for _, binding := range bindings {
		if !cmd.Flags().Changed(binding.name) {
			continue
		}
		switch binding.kind {
		case flagRawJSON:
			raw, err := cmd.Flags().GetString(binding.name)
			if err != nil {
				return collectedInputs{}, err
			}
			if strings.TrimSpace(raw) == "" {
				continue
			}
			if err := json.Unmarshal([]byte(raw), &jsonExtras); err != nil {
				return collectedInputs{}, fmt.Errorf("--json must be a JSON object: %w", err)
			}
			plugin.RestoreExactIntegerArguments(jsonExtras, json.RawMessage(raw), binding.schema)
		case flagComplexJSON:
			raw, err := cmd.Flags().GetString(binding.name)
			if err != nil {
				return collectedInputs{}, err
			}
			if strings.TrimSpace(raw) == "" {
				continue
			}
			var decoded any
			if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
				return collectedInputs{}, fmt.Errorf("--%s must be valid JSON: %w", binding.name, err)
			}
			if object, ok := decoded.(map[string]any); ok {
				plugin.RestoreExactIntegerArguments(object, json.RawMessage(raw), binding.schema)
			}
			if err := setCollectedArgument(out, sources, explicitNested, origins, binding, decoded); err != nil {
				return collectedInputs{}, err
			}
			if binding.nestUnder == "" {
				explicitTopLevel[binding.property] = true
			}
		case flagBool:
			v, err := cmd.Flags().GetBool(binding.name)
			if err != nil {
				return collectedInputs{}, err
			}
			if err := setCollectedArgument(out, sources, explicitNested, origins, binding, v); err != nil {
				return collectedInputs{}, err
			}
		case flagInt:
			v, err := cmd.Flags().GetInt(binding.name)
			if err != nil {
				return collectedInputs{}, err
			}
			if err := setCollectedArgument(out, sources, explicitNested, origins, binding, v); err != nil {
				return collectedInputs{}, err
			}
		case flagFloat:
			v, err := cmd.Flags().GetFloat64(binding.name)
			if err != nil {
				return collectedInputs{}, err
			}
			if err := setCollectedArgument(out, sources, explicitNested, origins, binding, v); err != nil {
				return collectedInputs{}, err
			}
		default:
			v, err := cmd.Flags().GetString(binding.name)
			if err != nil {
				return collectedInputs{}, err
			}
			if err := setCollectedArgument(out, sources, explicitNested, origins, binding, v); err != nil {
				return collectedInputs{}, err
			}
		}
	}
	// Merge --json AFTER explicit bindings, skipping any key already set
	// so explicit --flag values win deterministically over the JSON blob.
	for k, v := range jsonExtras {
		if nestedPropertyExplicit(explicitNested, k) {
			continue
		}
		// A top-level complex flag (e.g. --metadata) set wholesale wins
		// over the same key in --json; do not deep-merge --json into it.
		if explicitTopLevel[k] {
			continue
		}
		if _, alreadySet := out[k]; alreadySet {
			if mergeNestedJSON(out, explicitNested, k, v) {
				continue
			}
			continue
		}
		out[k] = v
		sources[k] = fmt.Sprintf("JSON parameter %q", k)
	}
	return collectedInputs{arguments: out, sources: sources}, nil
}

func setCollectedArgument(out map[string]any, sources map[string]string, explicitNested map[string]map[string]bool, origins map[string]string, binding flagBinding, value any) error {
	flagLabel := "flag --" + binding.name
	if binding.nestUnder == "" {
		if binding.kind == flagComplexJSON {
			return setObjectCollectedArgument(out, sources, origins, binding.property, binding, value)
		}
		return setScalarCollectedArgument(out, sources, origins, binding.property, binding, value, flagLabel)
	}
	parent := binding.nestUnder
	existingRaw, exists := out[parent]
	var nested map[string]any
	if exists {
		var ok bool
		nested, ok = existingRaw.(map[string]any)
		if !ok {
			if prior, ok := origins[parent]; ok && prior != binding.name {
				return conflictingExplicitValues(parent, prior, binding.name)
			}
			nested = map[string]any{}
			out[parent] = nested
		}
	} else {
		nested = map[string]any{}
		out[parent] = nested
	}
	path := parent + "." + binding.property
	if prior, ok := origins[path]; ok && prior != binding.name {
		existing, exists := nested[binding.property]
		if !exists || !collectedValuesEqual(existing, value) {
			return conflictingExplicitValues(path, prior, binding.name)
		}
	} else {
		nested[binding.property] = value
		origins[path] = binding.name
	}
	sources[parent] = flagLabel
	markExplicitNested(explicitNested, parent, binding.property)
	return nil
}

func setScalarCollectedArgument(out map[string]any, sources map[string]string, origins map[string]string, path string, binding flagBinding, value any, flagLabel string) error {
	if prior, ok := origins[path]; ok && prior != binding.name {
		existing, exists := out[path]
		if !exists || !collectedValuesEqual(existing, value) {
			return conflictingExplicitValues(path, prior, binding.name)
		}
		sources[path] = flagLabel
		return nil
	}
	out[path] = value
	origins[path] = binding.name
	sources[path] = flagLabel
	return nil
}

func setObjectCollectedArgument(out map[string]any, sources map[string]string, origins map[string]string, property string, binding flagBinding, value any) error {
	object, isObject := value.(map[string]any)
	if !isObject {
		if prior, ok := origins[property]; ok && prior != binding.name {
			existing, exists := out[property]
			if !exists || !collectedValuesEqual(existing, value) {
				return conflictingExplicitValues(property, prior, binding.name)
			}
			sources[property] = "flag --" + binding.name
			return nil
		}
		out[property] = value
		origins[property] = binding.name
		sources[property] = "flag --" + binding.name
		return nil
	}
	existingRaw, exists := out[property]
	var target map[string]any
	if exists {
		var ok bool
		target, ok = existingRaw.(map[string]any)
		if !ok {
			if prior, ok := origins[property]; ok && prior != binding.name {
				return conflictingExplicitValues(property, prior, binding.name)
			}
			target = map[string]any{}
			out[property] = target
		}
	} else {
		target = map[string]any{}
		out[property] = target
	}
	if err := mergeObjectCollectedArgument(target, origins, property, binding, object); err != nil {
		return err
	}
	sources[property] = "flag --" + binding.name
	return nil
}

func mergeObjectCollectedArgument(target map[string]any, origins map[string]string, containerPath string, binding flagBinding, object map[string]any) error {
	for key, value := range object {
		path := containerPath + "." + key
		if prior, ok := origins[path]; ok && prior != binding.name {
			existing, exists := target[key]
			if !exists || !collectedValuesEqual(existing, value) {
				return conflictingExplicitValues(path, prior, binding.name)
			}
			continue
		}
		target[key] = value
		origins[path] = binding.name
	}
	return nil
}

func markExplicitNested(explicitNested map[string]map[string]bool, parent, property string) {
	props := explicitNested[parent]
	if props == nil {
		props = map[string]bool{}
		explicitNested[parent] = props
	}
	props[property] = true
}

func conflictingExplicitValues(path, first, second string) error {
	return fmt.Errorf("conflicting values for %s: --%s and --%s disagree", path, first, second)
}

func collectedValuesEqual(a, b any) bool {
	aj, aerr := json.Marshal(a)
	bj, berr := json.Marshal(b)
	if aerr == nil && berr == nil {
		return bytes.Equal(aj, bj)
	}
	return fmt.Sprintf("%#v", a) == fmt.Sprintf("%#v", b)
}

func nestedPropertyExplicit(explicitNested map[string]map[string]bool, property string) bool {
	for _, props := range explicitNested {
		if props[property] {
			return true
		}
	}
	return false
}

func mergeNestedJSON(out map[string]any, explicitNested map[string]map[string]bool, key string, value any) bool {
	existing, ok := out[key].(map[string]any)
	if !ok {
		return false
	}
	incoming, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for nestedKey, nestedVal := range incoming {
		if explicitNested[key][nestedKey] {
			continue
		}
		if _, exists := existing[nestedKey]; exists {
			continue
		}
		existing[nestedKey] = nestedVal
	}
	return true
}

func nestedFlagTargets(props map[string]any) map[string]string {
	type candidate struct {
		parent string
		count  int
	}
	candidates := map[string]candidate{}
	for parent, raw := range props {
		def, _ := raw.(map[string]any)
		if !isObjectWithProperties(def) {
			continue
		}
		nestedProps, _ := def["properties"].(map[string]any)
		for nestedName := range nestedProps {
			topRaw, ok := props[nestedName]
			if !ok {
				continue
			}
			topDef, _ := topRaw.(map[string]any)
			if kindForProperty(topDef) == flagRawJSON {
				continue
			}
			c := candidates[nestedName]
			c.parent = parent
			c.count++
			candidates[nestedName] = c
		}
	}
	out := map[string]string{}
	for property, c := range candidates {
		if c.count == 1 {
			out[property] = c.parent
		}
	}
	return out
}

func isObjectWithProperties(def map[string]any) bool {
	if def == nil {
		return false
	}
	if _, ok := def["properties"].(map[string]any); !ok {
		return false
	}
	t, _ := def["type"].(string)
	return t == "" || t == "object"
}

func cliAliases(def map[string]any) []string {
	if def == nil {
		return nil
	}
	raw, ok := def["x-weft-cli-aliases"]
	if !ok {
		return nil
	}
	switch vals := raw.(type) {
	case []any:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if v != "" {
				out = append(out, v)
			}
		}
		return out
	default:
		return nil
	}
}

func registerFlagAliases(cmd *cobra.Command, aliases map[string]string) {
	if cmd == nil || len(aliases) == 0 {
		return
	}
	prior := cmd.Flags().GetNormalizeFunc()
	cmd.Flags().SetNormalizeFunc(func(fs *pflag.FlagSet, name string) pflag.NormalizedName {
		normalized := prior(fs, name)
		if canonical, ok := aliases[string(normalized)]; ok {
			return pflag.NormalizedName(canonical)
		}
		return normalized
	})
}

func schemaProperties(schema map[string]any) map[string]any {
	if schema == nil {
		return nil
	}
	props, _ := schema["properties"].(map[string]any)
	return props
}

func requiredProperties(schema map[string]any) []string {
	if schema == nil {
		return nil
	}
	raw, ok := schema["required"]
	if !ok {
		return nil
	}
	switch vals := raw.(type) {
	case []any:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if v != "" {
				out = append(out, v)
			}
		}
		return out
	default:
		return nil
	}
}

func kindForProperty(def map[string]any) flagKind {
	if def == nil {
		return flagString
	}
	t, _ := def["type"].(string)
	switch t {
	case "boolean":
		return flagBool
	case "integer":
		return flagInt
	case "number":
		return flagFloat
	case "object", "array":
		return flagRawJSON
	case "string":
		return flagString
	default:
		return flagString
	}
}

// propertyUsage builds the --help usage text for a flag from its JSON Schema
// property definition. The description (or title) is the base text; the
// machine-readable constraint keywords a property declares are rendered after
// it generically, so no caller has to hand-copy a number into prose. A declared
// keyword is rendered whenever it is PRESENT, including zero values
// (0, false, ""), because presence is the contract.
func propertyUsage(def map[string]any) string {
	if def == nil {
		return ""
	}
	base := ""
	if s, _ := def["description"].(string); s != "" {
		base = s
	} else if s, _ := def["title"].(string); s != "" {
		base = s
	}
	return strings.TrimSpace(base + constraintSuffix(def))
}

// constraintSuffix renders the declared numeric/boolean constraint keywords
// (default, minimum, maximum) as a single parenthetical. It is generic: it
// knows JSON Schema keyword names, never a tool, an action or a limit constant.
// It returns "" when the property declares none of them.
func constraintSuffix(def map[string]any) string {
	var parts []string
	if def == nil {
		return ""
	}
	if value, ok := def["default"]; ok {
		parts = append(parts, "default "+formatConstraintValue(value))
	}
	if value, ok := numericKeyword(def, "minimum"); ok {
		parts = append(parts, "min "+value)
	}
	if value, ok := numericKeyword(def, "maximum"); ok {
		parts = append(parts, "max "+value)
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// numericKeyword returns a schema keyword's value rendered as a JSON number
// when the keyword is present with a numeric value.
func numericKeyword(def map[string]any, key string) (string, bool) {
	raw, ok := def[key]
	if !ok {
		return "", false
	}
	if !isJSONNumber(raw) {
		return "", false
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return "", false
	}
	return string(data), true
}

func isJSONNumber(v any) bool {
	switch v.(type) {
	case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	default:
		return false
	}
}

// formatConstraintValue renders a declared default for the usage suffix. The
// value is JSON-marshalled so strings, booleans, numbers and compound defaults
// all read unambiguously; a value that cannot be marshalled falls back to
// fmt's default rendering.
func formatConstraintValue(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(data)
}

// complexPropertyUsage builds the --help usage text for a per-property
// complex (object/array) flag, appending a "(JSON)" hint so authors know
// the value must be a JSON literal. It also notes the shared --json
// catch-all remains available.
func complexPropertyUsage(def map[string]any) string {
	base := propertyUsage(def)
	if base == "" {
		base = "complex value"
	}
	return base + " (JSON; also settable via --json)"
}
