package schemas

import (
	"sort"
	"strings"
)

// Names returns the tool names of every embedded derived schema, sorted. The
// derived schemas are the generated runtime contract the host serves and the
// dispatch-time required-field check reads; callers that need the full set (so
// a new tool cannot be silently missed) must enumerate rather than hand-list.
func Names() ([]string, error) {
	entries, err := bundleFS.ReadDir(".")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		out = append(out, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(out)
	return out, nil
}
