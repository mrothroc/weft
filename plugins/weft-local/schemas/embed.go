package schemas

import (
	"embed"
	"encoding/json"
	"fmt"
	"sort"
)

//go:embed *.json
var bundleFS embed.FS

// Read returns the raw JSON schema bytes for a bundled weft-local tool schema.
func Read(name string) ([]byte, error) {
	return bundleFS.ReadFile(name + ".json")
}

// StatusEnums returns the union of all enum values declared on properties named
// "status" within the schema document.
func StatusEnums(name string) ([]string, error) {
	data, err := Read(name)
	if err != nil {
		return nil, fmt.Errorf("read schema %q: %w", name, err)
	}

	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse schema %q: %w", name, err)
	}

	seen := make(map[string]struct{})
	collectStatusEnums(raw, seen)
	if len(seen) == 0 {
		return nil, fmt.Errorf("schema %q does not declare any status enums", name)
	}

	out := make([]string, 0, len(seen))
	for state := range seen {
		out = append(out, state)
	}
	sort.Strings(out)
	return out, nil
}

func collectStatusEnums(node any, seen map[string]struct{}) {
	switch typed := node.(type) {
	case map[string]any:
		for key, value := range typed {
			if key == "status" {
				statusNode, ok := value.(map[string]any)
				if ok {
					if enumValues, ok := statusNode["enum"].([]any); ok {
						for _, enumValue := range enumValues {
							state, ok := enumValue.(string)
							if ok && state != "" {
								seen[state] = struct{}{}
							}
						}
					}
				}
			}
			collectStatusEnums(value, seen)
		}
	case []any:
		for _, item := range typed {
			collectStatusEnums(item, seen)
		}
	}
}
