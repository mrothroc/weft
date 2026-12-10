package weftlocal

import (
	"encoding/json"
	"fmt"
	"strings"
)

// --- Release label decoding ---

// labelList is the decode type for the release `labels` argument. The
// releases tool schema documents `labels` as a comma-separated STRING
// (e.g. "team:backend,risk:high"), which is what the pluginproxy CLI
// surface sends for a scalar `--labels a,b` flag. Historic MCP callers
// however send a JSON array of strings. labelList accepts BOTH wire
// shapes so the documented schema contract and the existing array
// callers both round-trip to the canonical []string the handlers use.
//
// Decoding rules:
//   - JSON string  "a,b" -> ["a","b"] (split on commas, trimmed, empties dropped)
//   - JSON string  ""    -> [] (explicit clear)
//   - JSON array   ["a","b"] -> ["a","b"] (passed through, trimmed, empties dropped)
//   - JSON null          -> [] (explicit clear)
//
// Without this, a JSON string from the proxy failed json.Unmarshal into a
// plain []string with INVALID_PARAMS ("cannot unmarshal string into ...
// labels of type []string").
type labelList []string

// UnmarshalJSON accepts either a comma-separated string or an array of
// strings, normalizing both to a trimmed, empty-dropped []string.
func (l *labelList) UnmarshalJSON(data []byte) error {
	values, err := decodeStringList(data, "labels", true)
	if err == nil {
		*l = labelList(values)
	}
	return err
}

// stringList accepts the scalar CLI shape and the structured array shape.
type stringList []string

func (l *stringList) UnmarshalJSON(data []byte) error {
	values, err := decodeStringList(data, "alternatives", false)
	if err == nil {
		*l = stringList(values)
	}
	return err
}

func decodeStringList(data []byte, field string, allowNull bool) ([]string, error) {
	trimmed := strings.TrimSpace(string(data))
	if allowNull && (trimmed == "" || trimmed == "null") {
		return []string{}, nil
	}
	var values []string
	if len(trimmed) > 0 {
		switch trimmed[0] {
		case '"':
			var value string
			if err := json.Unmarshal(data, &value); err != nil {
				return nil, fmt.Errorf("%s: %w", field, err)
			}
			return splitLabels(value), nil
		case '[':
			// Null array items decode silently into empty Go strings.
			// Alternatives require every item to be a JSON string.
			if !allowNull {
				var items []json.RawMessage
				if err := json.Unmarshal(data, &items); err != nil {
					return nil, fmt.Errorf("%s: %w", field, err)
				}
				for _, item := range items {
					if strings.TrimSpace(string(item)) == "null" {
						return nil, fmt.Errorf("%s: expected an array of strings", field)
					}
				}
			}
			if err := json.Unmarshal(data, &values); err != nil {
				return nil, fmt.Errorf("%s: %w", field, err)
			}
			return normalizeLabels(values), nil
		}
	}
	return nil, fmt.Errorf("%s: expected a comma-separated string or an array of strings, got %s", field, trimmed)
}

// slicePtr converts an optional labelList (as decoded into a pointer
// field) into the *[]string the update model expects. A nil pointer
// (argument absent) returns nil so "absent" is distinguished from
// "explicitly cleared"; a present labelList returns a non-nil pointer to
// a (possibly empty) []string.
func (l *labelList) slicePtr() *[]string {
	if l == nil {
		return nil
	}
	s := []string(*l)
	if s == nil {
		s = []string{}
	}
	return &s
}

// splitLabels parses a comma-separated label string into a normalized
// slice (trimmed, empty entries dropped).
func splitLabels(s string) []string {
	return normalizeLabels(strings.Split(s, ","))
}

// normalizeLabels trims each label and drops empties, preserving order.
func normalizeLabels(in []string) []string {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if v := strings.TrimSpace(raw); v != "" {
			out = append(out, v)
		}
	}
	return out
}
