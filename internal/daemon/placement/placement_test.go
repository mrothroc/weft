package placement

import (
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

func TestNormalizePlacementDefaultsAndRefusals(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"", "pool"}, {"pool", "pool"}, {"adhoc", "adhoc"},
		{"edge-1", "edge-1"}, {"unknown", "unknown"}, {"a", "a"},
		{" pool ", ""}, {"Edge", ""}, {"1edge", ""}, {"edge_1", ""}, {"-edge", ""},
		{"edge 1", ""}, {"a" + strings.Repeat("b", 63), ""},
	} {
		got, err := Normalize(tc.value)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("Normalize(%q)=%q,%v", tc.value, got, err)
		}
	}
}

func TestNamedSeparatesProviderPlacementsFromBuiltins(t *testing.T) {
	for value, want := range map[string]bool{"pool": false, "adhoc": false, "edge-1": true} {
		if got := Named(value); got != want {
			t.Fatalf("Named(%q)=%t, want %t", value, got, want)
		}
	}
}

// TestNamedGrammarMatchesManifestGrammar pins the host vocabulary to the
// manifest's placement-name rule, so a name a plugin can declare is exactly a
// name a caller can request. This package may import only fmt, so it keeps
// its own check; this test is what stops the two from drifting.
func TestNamedGrammarMatchesManifestGrammar(t *testing.T) {
	alphabet := []string{"", "a", "z", "0", "9", "-", "_", "A", " ", ".", "é"}
	var corpus []string
	for _, a := range alphabet {
		for _, b := range alphabet {
			for _, c := range alphabet {
				corpus = append(corpus, a+b+c)
			}
		}
	}
	corpus = append(corpus, "a"+strings.Repeat("b", 62), "a"+strings.Repeat("b", 63), "edge-1", "pool", "adhoc")
	for _, name := range corpus {
		normalized, err := Normalize(name)
		host := err == nil && Named(normalized) && name != ""
		if host != coreplugin.ValidPlacementName(name) {
			t.Fatalf("name %q: host named=%t manifest valid=%t", name, host, coreplugin.ValidPlacementName(name))
		}
	}
}
