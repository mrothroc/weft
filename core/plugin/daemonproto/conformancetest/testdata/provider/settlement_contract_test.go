package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/settlementtest"
)

// This file is exercised by the existing offline external-module harness. No
// host internal imports, replacement DTOs or extra shared-fixture exports exist.
var _ func(*testing.T, settlementtest.Factory) = settlementtest.Run

func TestPublicSettlementContract(t *testing.T) {
	command := daemonproto.DispatchSettlementCommand{Kind: "resolve", EscalationRevision: "revision", Answer: "answer", Actor: "actor", AcceptanceEffectID: "acceptance", AcceptanceCommandDigest: strings.Repeat("b", 64)}
	raw, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := daemonproto.DecodeLifecycle[daemonproto.DispatchSettlementCommand](raw, daemonproto.ValidateDispatchSettlement)
	if err != nil || decoded != command {
		t.Fatal("public semantic extension unavailable", err)
	}
	b := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "operation", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("a", 64), TaskID: "task", EscalationID: "escalation", SessionID: "session", PreparationID: "preparation", RepoRoot: "/project"}
	if digest, err := daemonproto.DispatchSettlementCommandDigest(b, decoded); err != nil || len(digest) != 64 {
		t.Fatal("public settlement digest unavailable", err)
	}
}
