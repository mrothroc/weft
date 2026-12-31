package e2eutil

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"wefthq.dev/weft/core/result"
)

func TestBudgetRejectionHandlerDisjointCategories(t *testing.T) {
	handler := BudgetRejectionHandler()
	seen := make(map[string]bool)
	// Cover both full runs in the AF redispatch capstone.
	for attempt := 1; attempt <= 22; attempt++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"gate_name":"verification"}`))
		handler.ServeHTTP(w, req)
		var verdict result.Result
		if err := json.Unmarshal(w.Body.Bytes(), &verdict); err != nil {
			t.Fatal(err)
		}
		if verdict.Passed || verdict.GateName != "verification" || len(verdict.Violations) != 1 {
			t.Fatalf("attempt %d: unexpected verdict %+v", attempt, verdict)
		}
		category := strings.ToLower(strings.TrimSpace(verdict.Violations[0].Type))
		if category == "" || category == "unclassified" || seen[category] {
			t.Fatalf("attempt %d: unusable or repeated category %q", attempt, category)
		}
		seen[category] = true
	}
}
