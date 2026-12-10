package weftlocal_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestArchitectureDocDesignFlowNamesAttestation pins the design-enforcement
// flow in the repository's architecture overview. On weft-local, `designs
// review` is structural and never approves; approval is an independent
// `designs attest`. The overview once drew review -> APPROVED ->
// ready_for_implementation, which sends a reader to a command that cannot
// approve.
func TestArchitectureDocDesignFlowNamesAttestation(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "architecture.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	start := strings.Index(doc, "## Design Enforcement Lifecycle")
	if start < 0 {
		t.Fatal("docs/architecture.md has no Design Enforcement Lifecycle section")
	}
	section := doc[start:]
	if end := strings.Index(section[3:], "\n## "); end >= 0 {
		section = section[:end+3]
	}
	text := strings.Join(strings.Fields(strings.ToLower(section)), " ")
	if strings.Contains(text, `designs action=review / \ approved`) {
		t.Error("the design flow still shows designs review returning APPROVED")
	}
	for _, term := range []string{"designs action=attest", "status_transition", "structural"} {
		if !strings.Contains(text, term) {
			t.Errorf("the design flow omits %q", term)
		}
	}
}
