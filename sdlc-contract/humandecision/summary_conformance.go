package humandecision

import "errors"

// SummaryRequest projects an authorized pending v1 request.
type SummaryRequest struct {
	RequestID, ProjectID, SubjectKind, RunID, TaskID, Question string
}

// SummaryPage returns the next ordered page, or an empty slice at end.
type SummaryPage func(offset int) ([]SummaryRequest, error)

func RunSummaryConformance(t ConformanceT, render func(SummaryPage) (string, error)) {
	t.Helper()
	rows := []SummaryRequest{
		{RequestID: "P2", ProjectID: "beta", SubjectKind: "project", Question: "Keep beta?"},
		{RequestID: "R7", ProjectID: "alpha", SubjectKind: "run", RunID: "42", Question: "Retry?"},
		{RequestID: "P3", ProjectID: "alpha", SubjectKind: "project", Question: "Ship Friday?"},
	}
	page := func(offset int) ([]SummaryRequest, error) { return rows[offset:min(offset+1, len(rows))], nil }
	const want = `3 pending decisions, 1 blocking
For the operator. You must not answer these questions. Ask now or finish work first.
- "R7" [blocking · project "alpha" · run "42"] "Retry?"
- "P2" [project "beta"] "Keep beta?"
- "P3" [project "alpha"] "Ship Friday?"
`
	if got, err := render(page); err != nil || got != want {
		t.Fatalf("summary %q, %v, want %q", got, err, want)
	}
	if got, err := render(func(offset int) ([]SummaryRequest, error) {
		if offset > 0 {
			return nil, errors.New("source unavailable")
		}
		return page(offset)
	}); err == nil || got != "" {
		t.Fatalf("partial summary %q, %v", got, err)
	}
}
