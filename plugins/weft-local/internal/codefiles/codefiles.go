// Package codefiles parses the code/review `code_files` wire parameter into a
// slice of file paths. The stdio code.review handler
// (plugins/weft-local/handlers_code.go) uses it so JSON-array and legacy
// comma-separated forms share one parser.
//
// The parameter is transported as a single JSON string for back-compat with
// the published tool schema. Two encodings are accepted:
//
//   - A JSON array of strings, e.g. `["/a/b.go","/has,comma/c.go"]`. This is
//     the preferred form because absolute paths can legally contain commas, so
//     the legacy comma-separated encoding cannot represent them unambiguously.
//   - A comma-separated string, e.g. `/a/b.go,/c/d.go`. Retained for
//     back-compat; entries are split on commas, trimmed, and empties dropped.
//
// Parse auto-detects the form: a value that parses as a JSON array of strings
// uses the array entries verbatim (no comma splitting), otherwise it falls
// back to comma-splitting.
package codefiles

import (
	"encoding/json"
	"strings"
)

// Parse converts the code_files wire value into a slice of trimmed, non-empty
// path entries. A JSON array of strings is preferred (so paths containing
// commas round-trip correctly); any other value is treated as the legacy
// comma-separated form.
func Parse(codeFiles string) []string {
	trimmed := strings.TrimSpace(codeFiles)
	if strings.HasPrefix(trimmed, "[") {
		if arr, ok := parseJSONArray(trimmed); ok {
			return arr
		}
		// Looked like JSON but did not parse as a string array — fall through
		// to comma-splitting so a malformed value is not silently dropped.
	}
	return parseCommaSeparated(codeFiles)
}

// parseJSONArray attempts to decode s as a JSON array of strings. It reports
// ok=false (so the caller falls back to comma-splitting) when s is not a valid
// JSON array of strings. Entries are trimmed and empties dropped, matching the
// comma-separated form's normalization.
func parseJSONArray(s string) ([]string, bool) {
	var raw []string
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		p := strings.TrimSpace(entry)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out, true
}

// parseCommaSeparated splits the legacy comma-separated form into trimmed,
// non-empty entries.
func parseCommaSeparated(codeFiles string) []string {
	parts := strings.Split(codeFiles, ",")
	out := make([]string, 0, len(parts))
	for _, raw := range parts {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}
