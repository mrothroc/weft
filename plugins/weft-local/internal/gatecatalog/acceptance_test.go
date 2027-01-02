package gatecatalog

import (
	"strings"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
)

func TestAcceptanceEvidenceContract(t *testing.T) {
	for _, entry := range Entries {
		if entry.Name != AcceptanceCheck {
			continue
		}
		if entry.EvaluationTimeout != verificationbudget.Command || entry.ValidateEvaluationPolicy || !strings.Contains(entry.EvidenceHelp, "go test") || !strings.Contains(entry.EvidenceHelp, "not_applicable") {
			t.Fatalf("incorrect acceptance declaration: %+v", entry)
		}
		return
	}
	t.Fatal("missing acceptance declaration")
}
