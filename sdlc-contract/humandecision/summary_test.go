package humandecision

import (
	"strings"
	"testing"
)

func TestSummaryConformance(t *testing.T) {
	RunSummaryConformance(t, PendingDecisionSummary)
	text, err := PendingDecisionSummary(func(offset int) ([]SummaryRequest, error) {
		if offset != 0 {
			return nil, nil
		}
		return []SummaryRequest{{RequestID: "r", ProjectID: "a", SubjectKind: "run", TaskID: "work", Question: "Escalation\n\"next\""}}, nil
	})
	if err != nil || !strings.Contains(text, `· task "work"] "\u0045scalation\n\"next\""`) {
		t.Fatal(text, err)
	}
}
