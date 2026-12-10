package docs

import (
	"os"
	"strings"
	"testing"
)

// TestExecutorAdaptersDoesNotClaimBuiltinsSpeakStdioProtocol guards the
// custom-executor guidance. The built-in adapters drive their engines through
// engine-specific recipes; only internal/executor/stdio speaks the line JSON
// protocol, and the shipped host does not register it. A sentence saying every
// adapter (or every built-in adapter) speaks that protocol misleads someone
// writing a custom executor into copying the wrong contract.
func TestExecutorAdaptersDoesNotClaimBuiltinsSpeakStdioProtocol(t *testing.T) {
	raw, err := os.ReadFile("executor-adapters.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	for _, claim := range []string{
		"every built-in adapter speaks",
		"built-in adapters speak",
		"contract every adapter implements",
		"every adapter speaks",
	} {
		if strings.Contains(text, claim) {
			t.Errorf("executor-adapters.md claims %q; the built-in adapters use engine-specific recipes, not the stdio protocol", claim)
		}
	}
	_, section, ok := strings.Cut(string(raw), "## Writing a Custom Executor")
	if !ok {
		t.Fatal("executor-adapters.md has no 'Writing a Custom Executor' section")
	}
	if !strings.Contains(section, "`internal/executor/builtins/builtins.go::Register`") {
		t.Error("'Writing a Custom Executor' must point at internal/executor/builtins/builtins.go::Register for which adapters the host registers")
	}
}
