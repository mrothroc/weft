package plugin

import "encoding/json"

// RestoreExactIntegerArguments preserves JSON numeric tokens for opted-in
// integer properties. Use it before merging caller overrides or injecting
// host arguments. All other properties retain the decoded wire values.
func RestoreExactIntegerArguments(args map[string]any, raw json.RawMessage, schema map[string]any) {
	properties, _ := schema["properties"].(map[string]any)
	if len(args) == 0 || len(properties) == 0 {
		return
	}
	var original map[string]json.RawMessage
	if err := json.Unmarshal(raw, &original); err != nil {
		return
	}
	for key, value := range args {
		token, ok := original[key]
		if !ok {
			continue
		}
		definition, _ := properties[key].(map[string]any)
		switch {
		case definition["type"] == "integer" && definition["x-weft-exact-integer"] == true:
			if len(token) > 0 && (token[0] == '-' || (token[0] >= '0' && token[0] <= '9')) {
				args[key] = json.Number(token)
			}
		case definition["type"] == "object":
			if object, ok := value.(map[string]any); ok {
				RestoreExactIntegerArguments(object, token, definition)
			}
		}
	}
}
