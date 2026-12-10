package docs

import (
	"os"
	"strings"
	"testing"
)

// AC3: the served executor-adapters topic documents phase 1's engine provenance
// fields and phase 2's gate-serving provider field, including the explicit
// empty provider and the host-recorded-only run inspect scope.
func TestExecutorAdaptersDocumentsProvenanceFields(t *testing.T) {
	raw, err := os.ReadFile("executor-adapters.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{
		"engine_provenance",
		`executor="pig"`,
		`adapter="pi"`,
		`provider="openrouter"`,
		`model="<m>"`,
		`gate="code_review" provider="weft-local"`,
		`provider=""`,
		"gate_evaluations",
		"run inspect",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("executor-adapters.md must document %q", want)
		}
	}
}
