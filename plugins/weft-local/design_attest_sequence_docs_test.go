package weftlocal_test

import (
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// TestDesignAttestFindingsContractDocumented pins the findings-contract prose the
// design review skill teaches: a spawned reviewer must be able to construct valid
// findings, pass them from a file, and know the size limit without guessing. The
// rules and exact refusal messages are asserted against the real handler and
// service by design_attest_refusals_wire_test.go, so they are not repeated here.
func TestDesignAttestFindingsContractDocumented(t *testing.T) {
	body, err := weftlocal.SkillsFS.ReadFile("skills/sdlc.md")
	if err != nil {
		t.Fatalf("read embedded skill: %v", err)
	}
	text := strings.Join(strings.Fields(strings.ToLower(string(body))), " ")

	for _, term := range []string{"findings", "message", "severity", "line", "findings_file", "256"} {
		if !strings.Contains(text, term) {
			t.Errorf("skills/sdlc.md findings contract is missing %q", term)
		}
	}
	if !strings.Contains(text, "needs_revision") {
		t.Error("skills/sdlc.md does not state that NEEDS_REVISION requires findings")
	}
}
