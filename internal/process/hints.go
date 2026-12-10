package process

import "strings"

// HintResolver resolves workflow hints from the process definition,
// substituting variable placeholders with runtime values.
type HintResolver struct {
	hints map[string]string
}

// NewHintResolver creates a HintResolver from a hints map.
// A nil map is safe (all Resolve calls return empty string).
func NewHintResolver(hints map[string]string) *HintResolver {
	return &HintResolver{hints: hints}
}

// Resolve returns the interpolated hint for the given key.
// Variable placeholders like {task_id} are replaced with values from vars.
// Returns empty string if the key is not found.
// Unknown variable placeholders are left as-is in the output.
// A nil vars map is safe.
func (r *HintResolver) Resolve(key string, vars map[string]string) string {
	template, ok := r.hints[key]
	if !ok {
		return ""
	}
	if vars == nil {
		return template
	}
	result := template
	for k, v := range vars {
		result = strings.ReplaceAll(result, "{"+k+"}", v)
	}
	return result
}
