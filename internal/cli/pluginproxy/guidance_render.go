package pluginproxy

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
)

type guidanceJSON struct {
	raw    []byte
	offset int
}

type guidanceReplacement struct {
	token guidanceJSON
	text  string
}

// renderPatternGuidance rewrites only command string tokens in complete JSON
// objects. The return flag describes MCP syntax still present in the guidance.
func renderPatternGuidance(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(raw) {
		return raw, false
	}
	root := guidanceJSON{raw: trimmed, offset: len(raw) - len(trimmed)}
	fields, ok := root.fields("pattern_guidance")
	if !ok {
		return raw, false
	}
	blocks := fields["pattern_guidance"]
	var edits []guidanceReplacement
	hasMCP := false
	for _, block := range blocks {
		fields, ok := block.fields("required_actions", "guidance")
		if !ok {
			return raw, hasMCP || len(edits) > 0
		}
		hasMCP = hasMCP || containsMCPProse(fields["guidance"])
		arrays := fields["required_actions"]
		for _, array := range arrays {
			steps, ok := array.items()
			if !ok {
				return raw, hasMCP || len(edits) > 0
			}
			for _, step := range steps {
				fields, ok := step.fields("command", "description")
				if !ok {
					return raw, hasMCP || len(edits) > 0
				}
				hasMCP = hasMCP || containsMCPProse(fields["description"])
				commands := fields["command"]
				for _, token := range commands {
					text := strings.TrimSpace(token.text())
					if !mcpActionHead.MatchString(text) {
						continue
					}
					if len(blocks) == 1 && len(arrays) == 1 && len(commands) == 1 {
						if rendered, ok := renderGuidanceCommand(text); ok {
							edits = append(edits, guidanceReplacement{token: token, text: rendered})
							continue
						}
					}
					hasMCP = true
				}
			}
		}
	}
	if len(edits) == 0 {
		return raw, hasMCP
	}
	var rendered bytes.Buffer
	last := 0
	for _, edit := range edits {
		start, end := edit.token.offset, edit.token.offset+len(edit.token.raw)
		if start < last || end > len(raw) || !bytes.Equal(raw[start:end], edit.token.raw) {
			return raw, true
		}
		rendered.Write(raw[last:start])
		encoded, _ := json.Marshal(edit.text)
		rendered.Write(encoded)
		last = end
	}
	rendered.Write(raw[last:])
	return rendered.Bytes(), hasMCP
}

func (v guidanceJSON) text() string {
	if len(v.raw) < 2 || v.raw[0] != '"' || v.raw[len(v.raw)-1] != '"' || !utf8.Valid(v.raw) {
		return ""
	}
	var value string
	_ = json.Unmarshal(v.raw, &value)
	return value
}

// fields and items retain raw token spans and duplicates along the selected
// path. The caller has checked that the source is a complete JSON object.
func (v guidanceJSON) fields(names ...string) (map[string][]guidanceJSON, bool) {
	if len(v.raw) == 0 || v.raw[0] != '{' {
		return nil, true
	}
	dec := json.NewDecoder(bytes.NewReader(v.raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string][]guidanceJSON)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, false
		}
		name, ok := key.(string)
		if !ok {
			return nil, false
		}
		child, ok := v.decodeValue(dec, ":")
		if !ok {
			return nil, false
		}
		if slices.Contains(names, name) {
			fields[name] = append(fields[name], child)
		}
	}
	return fields, true
}

func (v guidanceJSON) items() ([]guidanceJSON, bool) {
	if len(v.raw) == 0 || v.raw[0] != '[' {
		return nil, true
	}
	dec := json.NewDecoder(bytes.NewReader(v.raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return nil, false
	}
	var items []guidanceJSON
	separator := ""
	for dec.More() {
		child, ok := v.decodeValue(dec, separator)
		if !ok {
			return nil, false
		}
		items = append(items, child)
		separator = ","
	}
	return items, true
}

func (v guidanceJSON) decodeValue(dec *json.Decoder, separator string) (guidanceJSON, bool) {
	before := int(dec.InputOffset())
	var decoded json.RawMessage
	if err := dec.Decode(&decoded); err != nil {
		return guidanceJSON{}, false
	}
	end := int(dec.InputOffset())
	start := end - len(decoded)
	// The decoder advances past a member's colon and the whitespace before
	// its value. Check that the derived span starts after exactly that gap.
	if before < 0 || start < before || end > len(v.raw) ||
		string(bytes.Trim(v.raw[before:start], " \t\r\n")) != separator ||
		!bytes.Equal(v.raw[start:end], decoded) {
		return guidanceJSON{}, false
	}
	return guidanceJSON{raw: v.raw[start:end], offset: v.offset + start}, true
}

const guidanceInvocation = `([a-z][a-z0-9_-]*)[ \t]+action=([a-z][a-z0-9_-]*)`

var (
	mcpActionHead       = regexp.MustCompile(`^` + guidanceInvocation)
	mcpProseInvocation  = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])` + guidanceInvocation + `(?:$|[^A-Za-z0-9_-])`)
	guidanceKey         = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)=`)
	guidanceAtom        = regexp.MustCompile(`^[A-Za-z0-9_./:@,+%=-]+`)
	guidancePlaceholder = regexp.MustCompile(`^<[^<>]+>`)
	guidanceInteger     = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)$`)
	shellSafeValue      = regexp.MustCompile(`^[A-Za-z0-9_./:@,+%-]+$`)
)

func containsMCPProse(fields []guidanceJSON) bool {
	return slices.ContainsFunc(fields, func(v guidanceJSON) bool {
		return mcpProseInvocation.MatchString(v.text())
	})
}

type guidanceParam struct {
	key, value  string
	form        byte
	placeholder bool
}

func parseGuidanceParams(rest string) ([]guidanceParam, bool) {
	var params []guidanceParam
	seen := make(map[string]bool)
	for rest != "" {
		if rest[0] != ' ' && rest[0] != '\t' {
			return nil, false
		}
		rest = strings.TrimLeft(rest, " \t")
		match := guidanceKey.FindStringSubmatch(rest)
		if match == nil || seen[match[1]] {
			return nil, false
		}
		key := match[1]
		rest = rest[len(match[0]):]
		param, width := parseGuidanceValue(rest)
		if width == 0 {
			return nil, false
		}
		param.key = key
		params = append(params, param)
		seen[key] = true
		rest = rest[width:]
	}
	return params, true
}

func parseGuidanceValue(rest string) (guidanceParam, int) {
	if rest == "" {
		return guidanceParam{}, 0
	}
	param := guidanceParam{form: rest[0]}
	var width int
	switch param.form {
	case '"', '{', '[':
		dec := json.NewDecoder(strings.NewReader(rest))
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return guidanceParam{}, 0
		}
		width = int(dec.InputOffset())
		param.value = string(raw)
		if param.form == '"' && json.Unmarshal(raw, &param.value) != nil {
			return guidanceParam{}, 0
		}
	case '<':
		param.value = guidancePlaceholder.FindString(rest)
		width = len(param.value)
	default:
		param.value = guidanceAtom.FindString(rest)
		width = len(param.value)
	}
	if strings.ContainsFunc(param.value, unicode.IsControl) {
		return guidanceParam{}, 0
	}
	param.placeholder = param.value != "" && guidancePlaceholder.FindString(param.value) == param.value
	return param, width
}

func renderGuidanceCommand(command string) (string, bool) {
	match := mcpActionHead.FindStringSubmatch(command)
	if match == nil {
		return "", false
	}
	name, action := match[1], match[2]
	tool, ok := defaultRegistry.liveActionTool(name, action)
	if !ok {
		return "", false
	}
	params, ok := parseGuidanceParams(command[len(match[0]):])
	if !ok {
		return "", false
	}

	schema := actionFlagSchema(tool, action)
	scratch := &cobra.Command{Use: action}
	bindings := bindSchemaFlags(scratch, schema)
	words := []string{"weft", name, action}
	var placeholders []guidanceParam
	for _, param := range params {
		index := slices.IndexFunc(bindings, func(binding flagBinding) bool {
			return binding.property == param.key
		})
		// A positional-only compatibility key and a CLI alias have no
		// canonical binding for their exact MCP key on this action.
		if index < 0 {
			return "", false
		}
		binding := bindings[index]
		if binding.nestUnder != "" || !guidanceValueFits(param, binding, schema) {
			return "", false
		}

		if param.placeholder {
			placeholders = append(placeholders, param)
		} else if err := scratch.Flags().Set(binding.name, param.value); err != nil {
			return "", false
		}

		flag, quoted := "--"+binding.name, quoteGuidanceValue(param.value)
		if binding.kind == flagBool || strings.HasPrefix(param.value, "-") {
			words = append(words, flag+"="+quoted)
		} else {
			words = append(words, flag, quoted)
		}
	}
	inputs, err := collectArguments(scratch, bindings, action)
	if err != nil {
		return "", false
	}
	for _, param := range placeholders {
		inputs.arguments[param.key] = param.value
		inputs.sources[param.key] = "guidance placeholder"
	}
	if actionRequirementContract(tool, action).validate(inputs, bindings) != nil ||
		plugin.RefuseUnknownToolArguments(tool.Schema, inputs.arguments) != nil {
		return "", false
	}
	return strings.Join(words, " "), true
}

func guidanceValueFits(param guidanceParam, binding flagBinding, schema map[string]any) bool {
	switch binding.kind {
	case flagString:
		def, _ := schemaProperties(schema)[param.key].(map[string]any)
		kind, declared := def["type"]
		return (!declared || kind == "string") && param.form != '{' && param.form != '['
	case flagBool:
		return param.placeholder || param.form != '"' && (param.value == "true" || param.value == "false")
	case flagInt:
		return param.placeholder || param.form != '"' && guidanceInteger.MatchString(param.value)
	case flagFloat:
		return param.placeholder || param.form != '"' && len(param.value) > 0 &&
			strings.ContainsRune("-0123456789", rune(param.value[0])) && json.Valid([]byte(param.value))
	case flagComplexJSON:
		kind, _ := binding.schema["type"].(string)
		return kind == "object" && param.form == '{' || kind == "array" && param.form == '['
	default:
		return false
	}
}

func quoteGuidanceValue(value string) string {
	if shellSafeValue.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
