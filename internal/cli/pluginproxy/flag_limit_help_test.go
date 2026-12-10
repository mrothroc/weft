package pluginproxy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

// TestPropertyUsageRendersSchemaConstraints pins the generic contract: a flag's
// usage text is the schema description plus a parenthetical derived ONLY from
// the JSON Schema keywords the property declares (default/minimum/maximum).
// The host must never carry the numbers itself.
func TestPropertyUsageRendersSchemaConstraints(t *testing.T) {
	tests := []struct {
		name string
		def  map[string]any
		want string
	}{
		{
			name: "page size (releases shape)",
			def: map[string]any{
				"type":        "integer",
				"description": "Maximum number of items to return",
				"default":     float64(50),
				"minimum":     float64(1),
				"maximum":     float64(200),
			},
			want: "Maximum number of items to return (default 50, min 1, max 200)",
		},
		{
			name: "default and maximum without minimum",
			def: map[string]any{
				"type":        "integer",
				"description": "How many",
				"default":     float64(10),
				"maximum":     float64(20),
			},
			want: "How many (default 10, max 20)",
		},
		{
			name: "offset shape: default zero is declared and must render",
			def: map[string]any{
				"type":        "integer",
				"description": "Number of items to skip for pagination",
				"default":     float64(0),
				"minimum":     float64(0),
			},
			want: "Number of items to skip for pagination (default 0, min 0)",
		},
		{
			name: "maximum only",
			def: map[string]any{
				"type":        "integer",
				"description": "Bounded",
				"maximum":     float64(5),
			},
			want: "Bounded (max 5)",
		},
		{
			name: "boolean default false is declared and must render",
			def: map[string]any{
				"type":        "boolean",
				"description": "Include archived",
				"default":     false,
			},
			want: "Include archived (default false)",
		},
		{
			name: "string default empty string is declared and must render",
			def: map[string]any{
				"type":        "string",
				"description": "Filter by status",
				"default":     "",
			},
			want: "Filter by status (default \"\")",
		},
		{
			name: "title is used when there is no description",
			def: map[string]any{
				"type":    "integer",
				"title":   "Page size",
				"default": float64(3),
			},
			want: "Page size (default 3)",
		},
		{
			name: "no keywords: exactly the description (positive control)",
			def: map[string]any{
				"type":        "string",
				"description": "Filter by status",
			},
			want: "Filter by status",
		},
		{
			name: "no description, no keywords: empty",
			def:  map[string]any{"type": "string"},
			want: "",
		},
		{
			name: "keywords but no description or title: no leading space",
			def: map[string]any{
				"type":    "integer",
				"default": float64(50),
				"minimum": float64(1),
				"maximum": float64(200),
			},
			want: "(default 50, min 1, max 200)",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := propertyUsage(tc.def); got != tc.want {
				t.Errorf("propertyUsage() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestComplexPropertyUsageRendersConstraints proves the JSON-valued flag
// branches inherit the derived parenthetical as well.
func TestComplexPropertyUsageRendersConstraints(t *testing.T) {
	def := map[string]any{
		"type":        "object",
		"description": "Filter expression",
		"default":     map[string]any{"project_id": "p1"},
	}
	got := complexPropertyUsage(def)
	if !strings.Contains(got, "default") {
		t.Errorf("complexPropertyUsage() = %q, want the declared default rendered", got)
	}
	if !strings.HasSuffix(got, "(JSON; also settable via --json)") {
		t.Errorf("complexPropertyUsage() = %q, want the JSON hint to remain the suffix", got)
	}
}

// bundledSchemaPaths returns every bundled weft-local schema file (generator
// output). It resolves the module root with the existing pluginproxy test
// helper.
func bundledSchemaPaths(t *testing.T) []string {
	t.Helper()
	dir := filepath.Join(repoRootForPluginproxyTest(), "plugins", "weft-local", "schemas")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read bundled schema dir %s: %v", dir, err)
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	if len(paths) == 0 {
		t.Fatalf("no bundled schemas found under %s", dir)
	}
	return paths
}

// TestBundledSchemaUsageNeverDuplicatesAConstraint is the generic source guard:
// for every property of every bundled schema, the rendered usage must not print
// the same derived constraint twice. It fails if a description hand-copies a
// number that the schema also declares as a keyword, which is the exact defect
// this change removes. It is schema-agnostic: it reads the rendered text, not a
// list of known surfaces.
func TestBundledSchemaUsageNeverDuplicatesAConstraint(t *testing.T) {
	checked := 0
	for _, path := range bundledSchemaPaths(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		forEachSchemaProperty(doc, filepath.Base(path), func(where string, def map[string]any) {
			checked++
			usage := propertyUsage(def)
			for _, marker := range []string{"default", "min", "max"} {
				if got := countConstraintClauses(usage, marker); got > 1 {
					t.Errorf("%s: usage %q renders the %q constraint %d times; a hand-copied number duplicates a declared keyword", where, usage, marker, got)
				}
			}
		})
	}
	if checked == 0 {
		t.Fatal("no schema properties were checked; the guard would pass vacuously")
	}
}

// countConstraintClauses counts how many times a constraint marker starts a
// derived clause inside one usage string. A clause is the marker followed by a
// space and a value, and it is preceded by "(" or ", " (the derived suffix), so
// prose that merely contains the word "default" or "max" is not counted.
func countConstraintClauses(usage string, marker string) int {
	count := 0
	idx := 0
	for {
		i := strings.Index(usage[idx:], marker+" ")
		if i < 0 {
			return count
		}
		abs := idx + i
		clauseStart := abs == 0 ||
			usage[abs-1] == '(' ||
			(abs >= 2 && usage[abs-2:abs] == ", ")
		if clauseStart {
			count++
		}
		idx = abs + len(marker)
	}
}

// forEachSchemaProperty visits every property object in a JSON Schema document,
// including the per-action oneOf branches.
func forEachSchemaProperty(node any, where string, visit func(string, map[string]any)) {
	switch v := node.(type) {
	case map[string]any:
		if props, ok := v["properties"].(map[string]any); ok {
			for name, raw := range props {
				if def, ok := raw.(map[string]any); ok {
					visit(where+"."+name, def)
				}
			}
		}
		for key, child := range v {
			forEachSchemaProperty(child, where+"/"+key, visit)
		}
	case []any:
		for i, child := range v {
			forEachSchemaProperty(child, where+"["+strconv.Itoa(i)+"]", visit)
		}
	}
}

// TestListLimitHelpExplainsProviderDefault pins the --limit help to the fact
// that the CLI does not own the page size: an omitted --limit is not sent, so
// the serving provider chooses it. The host sentence must not copy any
// provider's number, which would drift from the provider's own default.
func TestListLimitHelpExplainsProviderDefault(t *testing.T) {
	const want = "When omitted, the serving provider chooses the page size; if more rows exist, stderr names the next --offset."
	if strings.ContainsAny(listLimitHelp, "0123456789") {
		t.Fatalf("listLimitHelp must not hard-code a page size: %q", listLimitHelp)
	}
	for name, limit := range map[string]map[string]any{
		"schema_declares_default": {"type": "integer", "description": "Maximum results", "default": float64(15)},
		"schema_has_no_default":   {"type": "integer", "description": "Maximum results"},
	} {
		t.Run(name, func(t *testing.T) {
			schema := listSchema()
			schema["properties"].(map[string]any)["limit"] = limit
			bt := testTool(schema, nil)
			root := &cobra.Command{Use: "weft"}
			if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
				t.Fatal(err)
			}
			stdout, _, err := executeCommand(t, root, bt.Name, "list", "--help")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stdout, want) {
				t.Errorf("--limit help must say the provider chooses the page size:\n%s", stdout)
			}
		})
	}
}
