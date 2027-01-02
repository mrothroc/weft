package docs

import (
	"os"
	"strings"
	"testing"
)

// AC4/AC5: the served executor-adapters topic documents the engine readiness
// preflight: the optional probe capability, that a missing/Unknown/erroring/bound
// probe proceeds, the refusal's outcome and exit convention, and the probing
// adapters' exact auth-status commands.
func TestExecutorAdaptersDocumentsReadinessPreflight(t *testing.T) {
	raw, err := os.ReadFile("executor-adapters.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{
		"ReadinessProbe",
		"ENGINE_AUTH_UNAVAILABLE",
		"outcome=refused",
		"exit 2",
		"codex login status",
		"claude auth status",
		"pig auth check --model MODEL --json --no-refresh",
		"OPENROUTER_API_KEY",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("executor-adapters.md must document %q for the readiness preflight", want)
		}
	}
}
