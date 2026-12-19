package verification

import (
	"reflect"
	"sort"
	"testing"
)

// The tables below mirror the characterization coverage in
// plugins/weft-local/internal/gates/acceptance (TestExtractACFilePaths,
// TestHasBehavioralPhrase), which pins the delegating wrappers. Keeping a
// copy here means the canonical owner's behavior stays pinned even if the
// acceptance gate's wrappers are ever reshaped.

func TestExtractACFilePaths_Canonical(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"single inline", "Publish `api/c2-openapi.yaml` as canonical", []string{"api/c2-openapi.yaml"}},
		{"bare path", "Update path/to/file.go to do X", []string{"path/to/file.go"}},
		{"url filtered", "See https://example.com/x/y.html", nil},
		{"absolute filtered", "Edit /etc/hosts/ignored.go", nil},
		{"version-like dotted not a path", "Bump v1.12 release", nil},
		{"multiple", "Edit core/foo.go and plugins/bar/baz.go", []string{"core/foo.go", "plugins/bar/baz.go"}},
		{"traversal filtered", "Edit ../escape/file.go", nil},
		{"wildcard filtered", "Edit core/*/file.go", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractACFilePaths(tt.in)
			sort.Strings(got)
			want := append([]string(nil), tt.want...)
			sort.Strings(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("ExtractACFilePaths(%q) = %v, want %v", tt.in, got, want)
			}
		})
	}
}

func TestExtractACFilePaths_RootFiles(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"root files with extensions", "Update README.md and `go.mod`. Write probe.md.", []string{"README.md", "go.mod", "probe.md"}},
		{"extensionless allowlist", "Edit Makefile, Dockerfile and LICENSE. Also check ./Dockerfile.", []string{"Dockerfile", "LICENSE", "Makefile"}},
		{"prose", "Labels (e.g., and i.e.) are prose. This sentence ends in a dot.", nil},
		{"numeric dots", "Versions v1.2 and 1.27.3, and a decimal of 0.75.", nil},
		{"domain and identifier", "See example.com and pkg.Func.", nil},
		{"whole names", "Ignore Makefiles, LICENSES, other-Makefile, LICENSE-old, NOTICE and src/Dockerfile.", nil},
		{"no partial paths", "Ignore https://example.com/probe.md, /probe.md, ../probe.md, */probe.md, <topic>_test.go and --report.json.", nil},
		{"test suffix shorthand", "Check _test.go and non-_test.go files, including worker_test.go.", []string{"worker_test.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractACFilePaths(tt.in)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ExtractACFilePaths(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestPathsIntersect(t *testing.T) {
	tests := []struct {
		name string
		refs []string
		diff []string
		want bool
	}{
		{"exact path", []string{"api/c2-openapi.yaml"}, []string{"api/c2-openapi.yaml"}, true},
		{"bare name matches nested base name", []string{"timeouts.go"}, []string{"plugins/weft-local/internal/gates/verification/timeouts.go"}, true},
		{"bare name missing", []string{"timeouts.go"}, []string{"plugins/weft-local/internal/gates/verification/base_comparison.go"}, false},
		{"bare name does not match extension suffix", []string{"timeouts.go"}, []string{"nested/timeouts.go.bak"}, false},
		{"root file matches itself", []string{"go.mod", "Makefile"}, []string{"Makefile"}, true},
		{"several diff paths share base name any satisfies", []string{"timeouts.go"}, []string{"a/timeouts.go", "b/timeouts.go"}, true},
		{"slash reference does not suffix-match", []string{"verification/timeouts.go"}, []string{"plugins/weft-local/internal/gates/verification/timeouts.go"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PathsIntersect(tt.refs, tt.diff); got != tt.want {
				t.Fatalf("PathsIntersect(%v, %v) = %v, want %v", tt.refs, tt.diff, got, tt.want)
			}
		})
	}
}

func TestHasBehavioralPhrase_Canonical(t *testing.T) {
	cases := []struct {
		name string
		ac   string
		want bool
	}{
		{"empty", "", false},
		{"whitespace", "   \n\t", false},
		{"verb returns", "the API returns the user", true},
		{"verb logs error", "the worker logs error on retry", true},
		{"verb auto-advances", "the workflow auto-advances on green", true},
		{"verb rolls back", "the migration rolls back on failure", true},
		{"http status 200", "responds with 200 for valid requests", true},
		{"http status non-2xx", "fails open on non-2xx responses", true},
		{"side-effect noun event", "publishes an event when complete", true},
		{"side-effect noun metric", "increments the request metric", true},
		{"prose with no triggers", "reorganize the directory tree", false},
		{"prose with no triggers — refactor only", "refactor the package layout", false},
		{"verb dispatches", "dispatches the task to a remote worker", true},
		{"side-effect noun cache", "the read populates the cache", true},
		{"http status 4xx", "rejects with 4xx for malformed input", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := HasBehavioralPhrase(tc.ac)
			if got != tc.want {
				t.Fatalf("HasBehavioralPhrase(%q) = %v, want %v", tc.ac, got, tc.want)
			}
		})
	}
}

// TestGoCommandGrammar_AssemblyEquivalence pins the convergence onto the
// shared goCommandGrammar fragment: the two assembled regexes must be
// byte-identical to the historical literals they replaced, so the
// single-sourcing is provably a no-op for matching behavior.
func TestGoCommandGrammar_AssemblyEquivalence(t *testing.T) {
	const legacyGoTestRe = "(?i)^-\\s+`?(go\\s+(?:test|vet|build)\\s+[^`]+?)`?\\s*(?:passes|pass|succeeds)?\\s*$"
	const legacyGoCommandRe = "(?i)(?:^-\\s+)?`?(go\\s+(?:test|vet|build)\\s+[^`]+?)`?\\s*(?:passes|pass|succeeds)?$"

	if got := goTestRe.String(); got != legacyGoTestRe {
		t.Errorf("goTestRe = %q, want legacy literal %q", got, legacyGoTestRe)
	}
	if got := goCommandRe.String(); got != legacyGoCommandRe {
		t.Errorf("goCommandRe = %q, want legacy literal %q", got, legacyGoCommandRe)
	}
}

// TestGoCommandAnchoring_CharacterizedDivergence pins the intentional
// behavioral divergence between the two consumers of goCommandGrammar:
// parser.go requires a raw-line bullet; steps.go (trimmed, bullet
// optional) accepts bare and embedded commands.
func TestGoCommandAnchoring_CharacterizedDivergence(t *testing.T) {
	// Bare command without a bullet: command for ParseSteps,
	// description-only for ParseAcceptanceCriteria.
	ac := "**Behavioral:**\ngo test ./... passes\n"

	steps, err := ParseSteps(ac)
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	if len(steps) != 1 || steps[0].Command != "go test ./..." {
		t.Fatalf("ParseSteps bare command = %+v, want single step with command %q", steps, "go test ./...")
	}

	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		t.Fatalf("ParseAcceptanceCriteria: %v", err)
	}
	if len(parsed.Behavioral) != 1 || parsed.Behavioral[0].Command != "" {
		t.Fatalf("ParseAcceptanceCriteria bare command = %+v, want single description-only check", parsed.Behavioral)
	}
}
