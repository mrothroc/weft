package worker

import (
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestGateFindingDisputesContractDocumentedAndInstructed(t *testing.T) {
	raw, err := os.ReadFile("../../docs/architecture/runner-contract.md")
	if err != nil {
		t.Fatalf("read runner contract: %v", err)
	}
	doc := string(raw)
	for _, want := range []string{
		"## Gate finding disputes",
		disputeRevisionInstruction,
		"GateDisputeGuard",
		"dispute_acknowledgements",
		"GateDisputeDigest",
		"DISPUTE_NOT_EVALUATED",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("runner-contract.md lacks %q", want)
		}
	}
	prompt := BuildRetryPrompt("Revise the implementation.", []gate.Violation{{Description: "wrong finding", Severity: "high"}}, nil, NewFakeActionClassProvider())
	if !strings.Contains(prompt, disputeRevisionInstruction) {
		t.Fatalf("retry prompt lacks the dispute instruction: %s", prompt)
	}
	if !strings.Contains(prompt, "<weft-gate-disputes>") || !strings.Contains(prompt, "finding_ref") {
		t.Fatalf("retry prompt lacks a dispute example: %s", prompt)
	}
}
